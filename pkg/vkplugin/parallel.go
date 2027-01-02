package vkplugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/internal/jev"
)

// PrimarySelector picks the first non-empty candidate in configured channel order.
type PrimarySelector struct{}

func (PrimarySelector) ID() string { return "primary" }
func (PrimarySelector) Select(_ context.Context, cands []CandidateResult) (int, error) {
	for i, c := range cands {
		if c.Err == "" && strings.TrimSpace(c.Text) != "" {
			return i, nil
		}
	}
	return -1, errors.New("vkplugin: no successful candidate")
}

// FastestSelector picks the non-empty candidate with the lowest LatencyMS.
type FastestSelector struct{}

func (FastestSelector) ID() string { return "fastest" }
func (FastestSelector) Select(_ context.Context, cands []CandidateResult) (int, error) {
	best := -1
	for i, c := range cands {
		if c.Err != "" || strings.TrimSpace(c.Text) == "" {
			continue
		}
		if best == -1 || c.LatencyMS < cands[best].LatencyMS {
			best = i
		}
	}
	if best == -1 {
		return -1, errors.New("vkplugin: no successful candidate")
	}
	return best, nil
}

// LongestSelector picks the non-empty candidate with the most Unicode runes.
type LongestSelector struct{}

func (LongestSelector) ID() string { return "longest" }
func (LongestSelector) Select(_ context.Context, cands []CandidateResult) (int, error) {
	best := -1
	bestLen := -1
	for i, c := range cands {
		if c.Err != "" {
			continue
		}
		n := len([]rune(strings.TrimSpace(c.Text)))
		if n == 0 {
			continue
		}
		if n > bestLen {
			bestLen = n
			best = i
		}
	}
	if best == -1 {
		return -1, errors.New("vkplugin: no successful candidate")
	}
	return best, nil
}

// JevSelector wraps internal/jev smart candidate arbitration with automatic
// fallback to PrimarySelector when Jev is disabled or fails.
type JevSelector struct {
	Config jev.Config
}

func (s JevSelector) ID() string { return "jev" }
func (s JevSelector) Select(ctx context.Context, cands []CandidateResult) (int, error) {
	validIdx := make([]int, 0, len(cands))
	texts := make([]string, 0, len(cands))
	for i, c := range cands {
		if c.Err == "" && strings.TrimSpace(c.Text) != "" {
			validIdx = append(validIdx, i)
			texts = append(texts, strings.TrimSpace(c.Text))
		}
	}
	if len(validIdx) == 0 {
		return -1, errors.New("vkplugin: no successful candidate")
	}
	if len(validIdx) == 1 || s.Config.Mode == "" || s.Config.Mode == jev.ModeOff {
		return validIdx[0], nil
	}
	pickCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	res, err := jev.Pick(pickCtx, s.Config, texts)
	if err != nil || res.Index < 0 || res.Index >= len(validIdx) {
		return validIdx[0], nil
	}
	return validIdx[res.Index], nil
}

// ParallelConfig configures a ParallelProvider that fans out audio concurrently
// to multiple child Providers (each with its own isolated FrameEncoder slot) and
// arbitrates the final transcript via CandidateSelector.
type ParallelConfig struct {
	ID       string
	Name     string
	Children []Provider
	// Selector chooses the winning final transcript (defaults to PrimarySelector).
	Selector CandidateSelector
	// PartialMode controls which channel's EventPartial is streamed upstream:
	// "primary" (first child, fallback to any) or "fastest" (first to emit).
	PartialMode string
	// GraceTimeout bounds how long ParallelProvider waits for slower channels
	// after the first channel produces a final result (defaults to 2500ms).
	GraceTimeout time.Duration
	// FinalTimeout bounds total wait after Finish() before settling (defaults to 10s).
	FinalTimeout time.Duration
}

// ParallelProvider is a composite Provider implementing concurrent multi-channel
// ASR fan-out + arbitration (插件套插件).
type ParallelProvider struct {
	cfg ParallelConfig
}

// NewParallelProvider constructs a validated ParallelProvider.
func NewParallelProvider(cfg ParallelConfig) (*ParallelProvider, error) {
	if len(cfg.Children) == 0 {
		return nil, errors.New("vkplugin: parallel provider requires at least 1 child")
	}
	for i, c := range cfg.Children {
		if c == nil {
			return nil, fmt.Errorf("vkplugin: parallel child[%d] is nil", i)
		}
	}
	if cfg.ID == "" {
		ids := make([]string, 0, len(cfg.Children))
		for _, c := range cfg.Children {
			ids = append(ids, c.Manifest().ID)
		}
		cfg.ID = "parallel:" + strings.Join(ids, "+")
	}
	if cfg.Name == "" {
		cfg.Name = cfg.ID
	}
	if cfg.Selector == nil {
		cfg.Selector = PrimarySelector{}
	}
	if cfg.PartialMode == "" {
		cfg.PartialMode = "primary"
	}
	if cfg.GraceTimeout <= 0 {
		cfg.GraceTimeout = 2500 * time.Millisecond
	}
	if cfg.FinalTimeout <= 0 {
		cfg.FinalTimeout = 10 * time.Second
	}
	return &ParallelProvider{cfg: cfg}, nil
}

func (p *ParallelProvider) Manifest() PluginManifest {
	return PluginManifest{
		ID:      p.cfg.ID,
		Name:    p.cfg.Name,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "composite",
		Builtin: true,
		Enabled: true,
		Audio:   DefaultSpeechSpec(),
	}
}

func (p *ParallelProvider) Init(cfg map[string]any, auth string) error {
	for _, c := range p.cfg.Children {
		if err := c.Init(cfg, auth); err != nil {
			return err
		}
	}
	return nil
}

func (p *ParallelProvider) Prewarm(ctx context.Context) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for _, c := range p.cfg.Children {
		wg.Add(1)
		go func(ch Provider) {
			defer wg.Done()
			if err := ch.Prewarm(ctx); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(c)
	}
	wg.Wait()
	return firstErr
}

func (p *ParallelProvider) VerifyAuth(ctx context.Context, auth string) error {
	var lastErr error
	for _, c := range p.cfg.Children {
		if err := c.VerifyAuth(ctx, auth); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

func (p *ParallelProvider) Close() error {
	var firstErr error
	for _, c := range p.cfg.Children {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type parallelSlot struct {
	idx        int
	provider   Provider
	id         string
	name       string
	audioSpec  AudioSpec
	mu         sync.Mutex
	enc        *frameEncoder
	sess       Session
	frameCh    chan []int16
	workerDone chan struct{}
	closeOnce  sync.Once
	started    time.Time
	done       bool
	text       string
	errMsg     string
	latency    int64
}

func (sl *parallelSlot) closeQueue() {
	sl.closeOnce.Do(func() {
		if sl.frameCh != nil {
			close(sl.frameCh)
		}
	})
}

func (p *ParallelProvider) StartSession(ctx context.Context, sessionID string, onEvent func(TranscriptEvent)) (Session, error) {
	sessCtx, sessCancel := context.WithCancel(ctx)
	ps := &parallelSession{
		cfg:       p.cfg,
		ctx:       sessCtx,
		cancel:    sessCancel,
		sessionID: sessionID,
		onEvent:   onEvent,
		observer:  candidateObserverFromContext(ctx),
		slots:     make([]*parallelSlot, len(p.cfg.Children)),
		allDoneCh: make(chan struct{}),
		firstCh:   make(chan struct{}),
	}

	// Non-blocking async dial + immediate per-slot pre-buffer queues so callers
	// (e.g. Android AIDL Binder / Spacebar long-press) start capturing PCM within
	// <2ms with zero dropped leading speech while cloud WS handshakes run in parallel.
	for i, child := range p.cfg.Children {
		m := child.Manifest()
		slot := &parallelSlot{
			idx:        i,
			provider:   child,
			id:         m.ID,
			name:       m.Name,
			audioSpec:  m.Audio,
			frameCh:    make(chan []int16, 512),
			workerDone: make(chan struct{}),
			started:    time.Now(),
		}
		ps.slots[i] = slot

		go func(workerSlot *parallelSlot) {
			defer close(workerSlot.workerDone)

			enc, err := newFrameEncoder(sessCtx, workerSlot.audioSpec)
			if err != nil {
				ps.handleChildEvent(workerSlot.idx, TranscriptEvent{
					ProviderID: workerSlot.id,
					SessionID:  ps.sessionID,
					Type:       EventError,
					Message:    err.Error(),
				})
				return
			}

			sess, err := workerSlot.provider.StartSession(sessCtx, fmt.Sprintf("%s#%d", sessionID, workerSlot.idx), func(ev TranscriptEvent) {
				ps.handleChildEvent(workerSlot.idx, ev)
			})
			if err != nil {
				_ = enc.Close(context.Background())
				ps.handleChildEvent(workerSlot.idx, TranscriptEvent{
					ProviderID: workerSlot.id,
					SessionID:  ps.sessionID,
					Type:       EventError,
					Message:    err.Error(),
				})
				return
			}

			// If session was cancelled while dialing, tear down immediately without leaking sockets.
			ps.mu.Lock()
			wasCancelled := ps.cancelled || ps.settled
			ps.mu.Unlock()
			if wasCancelled {
				_ = enc.Close(context.Background())
				_ = sess.Cancel()
				return
			}

			workerSlot.mu.Lock()
			workerSlot.enc = enc
			workerSlot.sess = sess
			workerSlot.mu.Unlock()

			// Drain all pre-buffered frames accumulated during handshake and subsequent live frames.
			for chunk := range workerSlot.frameCh {
				if sessCtx.Err() != nil {
					return
				}
				frames, ferr := enc.Feed(sessCtx, chunk)
				if ferr != nil {
					ps.handleChildEvent(workerSlot.idx, TranscriptEvent{
						ProviderID: workerSlot.id,
						SessionID:  ps.sessionID,
						Type:       EventError,
						Message:    ferr.Error(),
					})
					return
				}
				for _, fr := range frames {
					if perr := sess.PushFrame(sessCtx, fr); perr != nil {
						ps.handleChildEvent(workerSlot.idx, TranscriptEvent{
							ProviderID: workerSlot.id,
							SessionID:  ps.sessionID,
							Type:       EventError,
							Message:    perr.Error(),
						})
						return
					}
				}
			}
		}(slot)
	}

	return ps, nil
}

type parallelSession struct {
	mu            sync.Mutex
	cfg           ParallelConfig
	ctx           context.Context
	cancel        context.CancelFunc
	sessionID     string
	onEvent       func(TranscriptEvent)
	observer      CandidateObserver
	slots         []*parallelSlot
	partialLeader int // -1 until assigned in fastest mode
	settled       bool
	cancelled     bool
	firstMarked   bool
	allDoneMarked bool
	firstCh       chan struct{}
	allDoneCh     chan struct{}
}

func (ps *parallelSession) handleChildEvent(idx int, ev TranscriptEvent) {
	ps.mu.Lock()
	if ps.settled || ps.cancelled {
		ps.mu.Unlock()
		return
	}
	slot := ps.slots[idx]
	switch ev.Type {
	case EventPartial:
		slot.text = ev.Text
		emit := false
		if ps.cfg.PartialMode == "fastest" {
			if ps.partialLeader == 0 && ps.slots[0].text == "" && idx != 0 {
				ps.partialLeader = idx
			}
			emit = (idx == ps.partialLeader) || (ps.slots[ps.partialLeader].done && ps.slots[ps.partialLeader].errMsg != "")
		} else {
			// primary: prefer first non-failed slot
			leader := 0
			for i, s := range ps.slots {
				if !(s.done && s.errMsg != "") {
					leader = i
					break
				}
			}
			emit = (idx == leader)
		}
		snap := ps.snapshotLocked(-1)
		obs := ps.observer
		cb := ps.onEvent
		sid := ps.sessionID
		ps.mu.Unlock()

		if obs != nil {
			obs(sid, false, snap)
		}
		if emit && cb != nil {
			ev.SessionID = sid
			cb(ev)
		}
		return

	case EventFinal:
		if !slot.done {
			slot.done = true
			slot.text = ev.Text
			if ev.LatencyMS > 0 {
				slot.latency = ev.LatencyMS
			} else {
				slot.latency = time.Since(slot.started).Milliseconds()
			}
			if strings.TrimSpace(ev.Text) != "" && !ps.firstMarked {
				ps.firstMarked = true
				close(ps.firstCh)
			}
		}

	case EventError, EventAuthExpired:
		if !slot.done {
			slot.done = true
			if ev.Message != "" {
				slot.errMsg = ev.Message
			} else {
				slot.errMsg = string(ev.Type)
			}
			slot.latency = time.Since(slot.started).Milliseconds()
		}
	}

	if ps.allSlotsDoneLocked() && !ps.allDoneMarked {
		ps.allDoneMarked = true
		close(ps.allDoneCh)
	}
	snap := ps.snapshotLocked(-1)
	obs := ps.observer
	sid := ps.sessionID
	ps.mu.Unlock()

	if obs != nil {
		obs(sid, false, snap)
	}
}

func (ps *parallelSession) allSlotsDoneLocked() bool {
	for _, s := range ps.slots {
		if !s.done {
			return false
		}
	}
	return true
}

func (ps *parallelSession) snapshotLocked(selected int) []CandidateResult {
	out := make([]CandidateResult, len(ps.slots))
	for i, s := range ps.slots {
		out[i] = CandidateResult{
			ProviderID: s.id,
			Name:       s.name,
			Text:       s.text,
			LatencyMS:  s.latency,
			Err:        s.errMsg,
			Selected:   i == selected,
		}
	}
	return out
}

func (ps *parallelSession) PushFrame(ctx context.Context, frame EncodedFrame) error {
	ps.mu.Lock()
	if ps.settled || ps.cancelled {
		ps.mu.Unlock()
		return nil
	}
	pcm := frame.PCM16
	if len(pcm) == 0 && len(frame.RawBytes) >= 2 {
		pcm = dsp.PCM16BytesToInt16(frame.RawBytes)
	}
	if len(pcm) == 0 {
		ps.mu.Unlock()
		return nil
	}
	slots := make([]*parallelSlot, len(ps.slots))
	copy(slots, ps.slots)
	ps.mu.Unlock()

	for _, slot := range slots {
		if slot.frameCh == nil {
			continue
		}
		cp := make([]int16, len(pcm))
		copy(cp, pcm)
		select {
		case slot.frameCh <- cp:
		default:
			// Drop frame under extreme backpressure instead of blocking caller/peers.
		}
	}
	return nil
}

func (ps *parallelSession) Finish(ctx context.Context) error {
	ps.mu.Lock()
	if ps.settled || ps.cancelled {
		ps.mu.Unlock()
		return nil
	}
	slots := make([]*parallelSlot, len(ps.slots))
	copy(slots, ps.slots)
	ps.mu.Unlock()

	// Drain each slot's async dial + pre-buffered worker, flush encoder, and call Finish concurrently.
	var wg sync.WaitGroup
	for _, slot := range slots {
		wg.Add(1)
		go func(sl *parallelSlot) {
			defer wg.Done()
			sl.closeQueue()
			if sl.workerDone != nil {
				<-sl.workerDone
			}
			sl.mu.Lock()
			enc := sl.enc
			sess := sl.sess
			sl.mu.Unlock()
			if sess == nil {
				if enc != nil {
					_ = enc.Close(context.Background())
				}
				return
			}
			if enc != nil {
				if tail, err := enc.Flush(ctx); err == nil {
					for _, fr := range tail {
						_ = sess.PushFrame(ctx, fr)
					}
				}
				_ = enc.Close(ctx)
			}
			if err := sess.Finish(ctx); err != nil {
				ps.handleChildEvent(sl.idx, TranscriptEvent{
					ProviderID: sl.id,
					SessionID:  ps.sessionID,
					Type:       EventError,
					Message:    err.Error(),
				})
			}
		}(slot)
	}
	wg.Wait()

	// Wait for all slots or grace timeout after the first final result.
	finalTimer := time.NewTimer(ps.cfg.FinalTimeout)
	defer finalTimer.Stop()

	select {
	case <-ps.allDoneCh:
	case <-ps.firstCh:
		graceTimer := time.NewTimer(ps.cfg.GraceTimeout)
		select {
		case <-ps.allDoneCh:
		case <-graceTimer.C:
		case <-ctx.Done():
		}
		graceTimer.Stop()
	case <-finalTimer.C:
	case <-ctx.Done():
	}

	ps.mu.Lock()
	if ps.settled || ps.cancelled {
		ps.mu.Unlock()
		return nil
	}
	ps.settled = true
	cands := ps.snapshotLocked(-1)
	cb := ps.onEvent
	obs := ps.observer
	sid := ps.sessionID
	ps.mu.Unlock()

	// Cancel any straggler children so sockets don't leak.
	for _, sl := range slots {
		sl.mu.Lock()
		sess := sl.sess
		sl.mu.Unlock()
		if !sl.done && sess != nil {
			_ = sess.Cancel()
		}
	}
	if ps.cancel != nil {
		ps.cancel()
	}

	winnerIdx, selErr := ps.cfg.Selector.Select(ctx, cands)
	if winnerIdx >= 0 && winnerIdx < len(cands) {
		cands[winnerIdx].Selected = true
		if obs != nil {
			obs(sid, true, cands)
		}
		if cb != nil {
			w := cands[winnerIdx]
			cb(TranscriptEvent{
				ProviderID: w.ProviderID,
				SessionID:  sid,
				Type:       EventFinal,
				Text:       w.Text,
				LatencyMS:  w.LatencyMS,
			})
		}
		return nil
	}

	if obs != nil {
		obs(sid, true, cands)
	}
	// Distinguish clean silence (at least one healthy channel succeeded with empty transcript)
	// from genuine provider/network failures. Clean silence must settle as EventFinal("") so
	// outer FailoverProvider does NOT put the healthy primary dual-channel into a 20s cooldown!
	anyCleanSuccess := false
	for _, c := range cands {
		if c.Err == "" {
			anyCleanSuccess = true
			break
		}
	}
	if anyCleanSuccess {
		if cb != nil {
			cb(TranscriptEvent{
				ProviderID: ps.cfg.ID,
				SessionID:  sid,
				Type:       EventFinal,
				Text:       "",
			})
		}
		return nil
	}

	errMsg := "all parallel channels failed"
	if selErr != nil {
		errMsg = selErr.Error()
	}
	for _, c := range cands {
		if c.Err != "" {
			errMsg = fmt.Sprintf("%s: %s", c.ProviderID, c.Err)
			break
		}
	}
	if cb != nil {
		cb(TranscriptEvent{
			ProviderID: ps.cfg.ID,
			SessionID:  sid,
			Type:       EventError,
			Retryable:  true,
			Message:    errMsg,
		})
	}
	return nil
}

func (ps *parallelSession) Cancel() error {
	ps.mu.Lock()
	if ps.cancelled {
		ps.mu.Unlock()
		return nil
	}
	ps.cancelled = true
	slots := make([]*parallelSlot, len(ps.slots))
	copy(slots, ps.slots)
	ps.mu.Unlock()

	// Abort any in-flight child dials immediately before waiting for workers to exit.
	if ps.cancel != nil {
		ps.cancel()
	}

	for _, sl := range slots {
		sl.closeQueue()
		if sl.workerDone != nil {
			<-sl.workerDone
		}
		sl.mu.Lock()
		enc := sl.enc
		sess := sl.sess
		sl.mu.Unlock()
		if enc != nil {
			_ = enc.Close(context.Background())
		}
		if sess != nil {
			_ = sess.Cancel()
		}
	}
	return nil
}
