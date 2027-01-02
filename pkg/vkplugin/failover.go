package vkplugin

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
)

// FailoverConfig configures a FailoverProvider that tries ordered child Providers
// and can seamlessly replay buffered session audio to the next child if the active
// child fails mid-stream before emitting a final result.
type FailoverConfig struct {
	ID       string
	Name     string
	Children []Provider
	// Strategy: "order" (default) or "rotate".
	Strategy string
	// Cooldown temporarily deprioritizes a child after failure (default 20s).
	Cooldown time.Duration
	// MaxReplaySamples caps buffered PCM16 samples for mid-stream failover (default 15s = 240000).
	MaxReplaySamples int
}

// FailoverProvider is a composite Provider supporting both start-time and
// mid-stream audio-replay failover across arbitrary child Providers.
type FailoverProvider struct {
	cfg      FailoverConfig
	mu       sync.Mutex
	cooldown map[int]time.Time
	rr       atomic.Uint64
}

func NewFailoverProvider(cfg FailoverConfig) (*FailoverProvider, error) {
	if len(cfg.Children) == 0 {
		return nil, errors.New("vkplugin: failover provider requires at least 1 child")
	}
	for i, c := range cfg.Children {
		if c == nil {
			return nil, fmt.Errorf("vkplugin: failover child[%d] is nil", i)
		}
	}
	if cfg.ID == "" {
		cfg.ID = "failover:" + cfg.Children[0].Manifest().ID
	}
	if cfg.Name == "" {
		cfg.Name = cfg.ID
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 20 * time.Second
	}
	if cfg.MaxReplaySamples <= 0 {
		cfg.MaxReplaySamples = 15 * dsp.SampleRate
	}
	return &FailoverProvider{
		cfg:      cfg,
		cooldown: make(map[int]time.Time),
	}, nil
}

func (f *FailoverProvider) Manifest() PluginManifest {
	return PluginManifest{
		ID:      f.cfg.ID,
		Name:    f.cfg.Name,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "composite",
		Builtin: true,
		Enabled: true,
		Audio:   DefaultSpeechSpec(),
	}
}

func (f *FailoverProvider) Init(cfg map[string]any, auth string) error {
	for _, c := range f.cfg.Children {
		if err := c.Init(cfg, auth); err != nil {
			return err
		}
	}
	return nil
}

func (f *FailoverProvider) Prewarm(ctx context.Context) error {
	for _, idx := range f.orderedIndices() {
		if err := f.cfg.Children[idx].Prewarm(ctx); err == nil {
			return nil
		}
	}
	return nil
}

func (f *FailoverProvider) VerifyAuth(ctx context.Context, auth string) error {
	var lastErr error
	for _, idx := range f.orderedIndices() {
		if err := f.cfg.Children[idx].VerifyAuth(ctx, auth); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

func (f *FailoverProvider) Close() error {
	var firstErr error
	for _, c := range f.cfg.Children {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (f *FailoverProvider) markFailure(idx int) {
	f.mu.Lock()
	f.cooldown[idx] = time.Now().Add(f.cfg.Cooldown)
	f.mu.Unlock()
}

func (f *FailoverProvider) markSuccess(idx int) {
	f.mu.Lock()
	delete(f.cooldown, idx)
	f.mu.Unlock()
}

func (f *FailoverProvider) orderedIndices() []int {
	n := len(f.cfg.Children)
	base := make([]int, n)
	start := 0
	if f.cfg.Strategy == "rotate" && n > 1 {
		start = int(f.rr.Add(1)-1) % n
	}
	for i := 0; i < n; i++ {
		base[i] = (start + i) % n
	}
	now := time.Now()
	f.mu.Lock()
	active := make([]int, 0, n)
	cooled := make([]int, 0)
	for _, idx := range base {
		if until, ok := f.cooldown[idx]; ok && now.Before(until) {
			cooled = append(cooled, idx)
		} else {
			active = append(active, idx)
		}
	}
	f.mu.Unlock()
	return append(active, cooled...)
}

func (f *FailoverProvider) StartSession(ctx context.Context, sessionID string, onEvent func(TranscriptEvent)) (Session, error) {
	order := f.orderedIndices()
	fs := &failoverSession{
		parent:    f,
		ctx:       ctx,
		sessionID: sessionID,
		onEvent:   onEvent,
		order:     order,
		maxReplay: f.cfg.MaxReplaySamples,
	}
	if err := fs.openNextAttempt(ctx, false); err != nil {
		return nil, err
	}
	return fs, nil
}

type failoverSession struct {
	mu          sync.Mutex
	parent      *FailoverProvider
	ctx         context.Context
	sessionID   string
	onEvent     func(TranscriptEvent)
	order       []int
	cursor      int
	activeIdx   int
	activeGen   uint64
	activeEnc   *frameEncoder
	activeSess  Session
	replayPCM   []int16
	maxReplay   int
	finishing   bool
	settled     bool
	cancelled   bool
	attemptDone chan attemptOutcome
}

type attemptOutcome struct {
	gen uint64
	ok  bool
	err string
}

func (fs *failoverSession) openNextAttempt(ctx context.Context, replay bool) error {
	var lastErr error
	for fs.cursor < len(fs.order) {
		idx := fs.order[fs.cursor]
		fs.cursor++
		child := fs.parent.cfg.Children[idx]
		enc, err := newFrameEncoder(ctx, child.Manifest().Audio)
		if err != nil {
			fs.parent.markFailure(idx)
			lastErr = err
			continue
		}

		fs.activeGen++
		gen := fs.activeGen
		outcomeCh := make(chan attemptOutcome, 1)
		sess, err := child.StartSession(ctx, fmt.Sprintf("%s~try%d", fs.sessionID, gen), func(ev TranscriptEvent) {
			fs.handleEvent(gen, idx, outcomeCh, ev)
		})
		if err != nil {
			_ = enc.Close(ctx)
			fs.parent.markFailure(idx)
			lastErr = err
			continue
		}

		fs.activeIdx = idx
		fs.activeEnc = enc
		fs.activeSess = sess
		fs.attemptDone = outcomeCh

		if replay && len(fs.replayPCM) > 0 {
			frames, err := enc.Feed(ctx, fs.replayPCM)
			if err != nil {
				_ = enc.Close(ctx)
				_ = sess.Cancel()
				fs.parent.markFailure(idx)
				lastErr = err
				continue
			}
			pushFailed := false
			for _, fr := range frames {
				if err := sess.PushFrame(ctx, fr); err != nil {
					pushFailed = true
					lastErr = err
					break
				}
			}
			if pushFailed {
				_ = enc.Close(ctx)
				_ = sess.Cancel()
				fs.parent.markFailure(idx)
				continue
			}
		}
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("no remaining failover candidates")
	}
	return fmt.Errorf("vkplugin: failover %q exhausted: %w", fs.parent.cfg.ID, lastErr)
}

func (fs *failoverSession) handleEvent(gen uint64, idx int, outcomeCh chan attemptOutcome, ev TranscriptEvent) {
	fs.mu.Lock()
	if fs.cancelled || fs.settled || gen != fs.activeGen {
		fs.mu.Unlock()
		return
	}
	switch ev.Type {
	case EventPartial:
		cb := fs.onEvent
		sid := fs.sessionID
		fs.mu.Unlock()
		if cb != nil {
			ev.SessionID = sid
			cb(ev)
		}
		return

	case EventFinal:
		fs.settled = true
		fs.parent.markSuccess(idx)
		cb := fs.onEvent
		sid := fs.sessionID
		select {
		case outcomeCh <- attemptOutcome{gen: gen, ok: true}:
		default:
		}
		fs.mu.Unlock()
		if cb != nil {
			ev.SessionID = sid
			cb(ev)
		}
		return

	case EventError, EventAuthExpired:
		fs.parent.markFailure(idx)
		msg := ev.Message
		if msg == "" {
			msg = string(ev.Type)
		}
		select {
		case outcomeCh <- attemptOutcome{gen: gen, ok: false, err: msg}:
		default:
		}
		// If we are still streaming (before Finish), proactively fail over now!
		if !fs.finishing {
			oldEnc := fs.activeEnc
			oldSess := fs.activeSess
			err := fs.openNextAttempt(fs.ctx, true)
			if err != nil {
				fs.settled = true
				cb := fs.onEvent
				sid := fs.sessionID
				fs.mu.Unlock()
				if oldEnc != nil {
					_ = oldEnc.Close(context.Background())
				}
				if oldSess != nil {
					_ = oldSess.Cancel()
				}
				if cb != nil {
					cb(TranscriptEvent{
						ProviderID: fs.parent.cfg.ID,
						SessionID:  sid,
						Type:       EventError,
						Retryable:  true,
						Message:    msg,
					})
				}
				return
			}
			fs.mu.Unlock()
			if oldEnc != nil {
				_ = oldEnc.Close(context.Background())
			}
			if oldSess != nil {
				_ = oldSess.Cancel()
			}
			return
		}
		fs.mu.Unlock()
	}
}

func (fs *failoverSession) PushFrame(ctx context.Context, frame EncodedFrame) error {
	fs.mu.Lock()
	if fs.cancelled || fs.settled || fs.finishing {
		fs.mu.Unlock()
		return nil
	}
	pcm := frame.PCM16
	if len(pcm) == 0 && len(frame.RawBytes) >= 2 {
		pcm = dsp.PCM16BytesToInt16(frame.RawBytes)
	}
	if len(pcm) == 0 {
		fs.mu.Unlock()
		return nil
	}
	if len(fs.replayPCM) < fs.maxReplay {
		remain := fs.maxReplay - len(fs.replayPCM)
		if len(pcm) <= remain {
			fs.replayPCM = append(fs.replayPCM, pcm...)
		} else {
			fs.replayPCM = append(fs.replayPCM, pcm[:remain]...)
		}
	}
	enc := fs.activeEnc
	sess := fs.activeSess
	fs.mu.Unlock()

	if enc == nil || sess == nil {
		return nil
	}
	frames, err := enc.Feed(ctx, pcm)
	if err != nil {
		return err
	}
	for _, fr := range frames {
		if err := sess.PushFrame(ctx, fr); err != nil {
			fs.mu.Lock()
			fs.parent.markFailure(fs.activeIdx)
			if ferr := fs.openNextAttempt(ctx, true); ferr != nil {
				fs.mu.Unlock()
				return ferr
			}
			fs.mu.Unlock()
			return nil
		}
	}
	return nil
}

func (fs *failoverSession) Finish(ctx context.Context) error {
	fs.mu.Lock()
	if fs.cancelled || fs.settled {
		fs.mu.Unlock()
		return nil
	}
	fs.finishing = true
	fs.mu.Unlock()

	for {
		fs.mu.Lock()
		if fs.cancelled || fs.settled {
			fs.mu.Unlock()
			return nil
		}
		enc := fs.activeEnc
		sess := fs.activeSess
		outcomeCh := fs.attemptDone
		idx := fs.activeIdx
		fs.mu.Unlock()

		var finishErr error
		if enc != nil {
			if tail, err := enc.Flush(ctx); err == nil {
				for _, fr := range tail {
					if err := sess.PushFrame(ctx, fr); err != nil {
						finishErr = err
						break
					}
				}
			} else {
				finishErr = err
			}
			_ = enc.Close(ctx)
		}
		if finishErr == nil && sess != nil {
			finishErr = sess.Finish(ctx)
		}

		if finishErr == nil {
			select {
			case out := <-outcomeCh:
				if out.ok {
					return nil
				}
				finishErr = errors.New(out.err)
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Second):
				finishErr = errors.New("failover attempt timed out waiting for final")
			}
		}

		// Active attempt failed during Finish: try next candidate with full audio replay.
		fs.mu.Lock()
		fs.parent.markFailure(idx)
		if fs.settled || fs.cancelled {
			fs.mu.Unlock()
			return nil
		}
		if err := fs.openNextAttempt(ctx, true); err != nil {
			fs.settled = true
			cb := fs.onEvent
			sid := fs.sessionID
			fs.mu.Unlock()
			if cb != nil {
				cb(TranscriptEvent{
					ProviderID: fs.parent.cfg.ID,
					SessionID:  sid,
					Type:       EventError,
					Retryable:  true,
					Message:    finishErr.Error(),
				})
			}
			return nil
		}
		fs.mu.Unlock()
	}
}

func (fs *failoverSession) Cancel() error {
	fs.mu.Lock()
	if fs.cancelled {
		fs.mu.Unlock()
		return nil
	}
	fs.cancelled = true
	enc := fs.activeEnc
	sess := fs.activeSess
	fs.mu.Unlock()

	if enc != nil {
		_ = enc.Close(context.Background())
	}
	if sess != nil {
		return sess.Cancel()
	}
	return nil
}
