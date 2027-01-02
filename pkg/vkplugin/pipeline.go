package vkplugin

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
)

// PipelineConfig configures a composable PipelineProvider (插件套插件容器):
//
//	PCM16 -> [AudioPlugins...] -> FrameEncoder (PCM16 or isolated libopus.wasm) -> Child Provider -> [TextPlugins...]
//
// Because PipelineProvider itself implements Provider (accepting unified 16 kHz mono PCM16),
// it can wrap any single provider, ParallelProvider, FailoverProvider, WASM plugin, or another
// PipelineProvider, and can in turn be wrapped or embedded as a single plugin by any host.
type PipelineConfig struct {
	ID           string
	Name         string
	Child        Provider
	AudioPlugins []AudioPlugin
	TextPlugins  []TextPlugin
	// ApplyTextToPartial optionally applies non-network TextPlugins (e.g., hotwords)
	// to EventPartial updates as well. Defaults to false (final-only).
	ApplyTextToPartial bool
}

// PipelineProvider wraps a child Provider with composable audio preprocessing,
// automatic PCM16/Opus framing, and text postprocessing.
type PipelineProvider struct {
	cfg PipelineConfig
}

// NewPipelineProvider constructs a validated PipelineProvider.
func NewPipelineProvider(cfg PipelineConfig) (*PipelineProvider, error) {
	if cfg.Child == nil {
		return nil, errors.New("vkplugin: pipeline requires a non-nil child provider")
	}
	if cfg.ID == "" {
		cfg.ID = "pipeline:" + cfg.Child.Manifest().ID
	}
	if cfg.Name == "" {
		cfg.Name = cfg.Child.Manifest().Name
	}
	return &PipelineProvider{cfg: cfg}, nil
}

func (p *PipelineProvider) Manifest() PluginManifest {
	cm := p.cfg.Child.Manifest()
	kind := cm.Kind
	if kind == "" {
		kind = "composite"
	}
	return PluginManifest{
		ID:      p.cfg.ID,
		Name:    p.cfg.Name,
		Version: "1.0.0",
		API:     "v1",
		Kind:    kind,
		Builtin: true,
		Enabled: true,
		// Externally a PipelineProvider always accepts canonical 16 kHz mono PCM16;
		// internal Opus encoding is handled transparently per child AudioSpec.
		Audio: DefaultSpeechSpec(),
		Auth:  cm.Auth,
		Net:   cm.Net,
	}
}

func (p *PipelineProvider) Init(cfg map[string]any, auth string) error {
	return p.cfg.Child.Init(cfg, auth)
}

func (p *PipelineProvider) Prewarm(ctx context.Context) error {
	return p.cfg.Child.Prewarm(ctx)
}

func (p *PipelineProvider) VerifyAuth(ctx context.Context, auth string) error {
	return p.cfg.Child.VerifyAuth(ctx, auth)
}

func (p *PipelineProvider) Close() error {
	return p.cfg.Child.Close()
}

func (p *PipelineProvider) StartSession(ctx context.Context, sessionID string, onEvent func(TranscriptEvent)) (Session, error) {
	childSpec := p.cfg.Child.Manifest().Audio
	childKind := p.cfg.Child.Manifest().Kind
	isOffline := childKind == "offline"

	// Build per-session audio processor chain, automatically skipping cloud-only
	// transforms (e.g., McAdams voiceprint anonymization) for offline engines.
	procs := make([]AudioProcessor, 0, len(p.cfg.AudioPlugins))
	for _, ap := range p.cfg.AudioPlugins {
		if ap == nil {
			continue
		}
		if isOffline && ap.SkipForOffline() {
			continue
		}
		procs = append(procs, ap.NewProcessor())
	}

	enc, err := newFrameEncoder(ctx, childSpec)
	if err != nil {
		return nil, err
	}

	profileID := profileIDFromContext(ctx)
	wrappedOnEvent := func(ev TranscriptEvent) {
		if onEvent == nil {
			return
		}
		switch ev.Type {
		case EventFinal:
			text := ev.Text
			meta := TextMeta{
				SessionID:  sessionID,
				ProviderID: ev.ProviderID,
				ProfileID:  profileID,
				LatencyMS:  ev.LatencyMS,
			}
			for _, tp := range p.cfg.TextPlugins {
				if tp == nil {
					continue
				}
				out, err := tp.Process(ctx, text, meta)
				if err == nil {
					text = out
				}
			}
			ev.Text = text
		case EventPartial:
			if p.cfg.ApplyTextToPartial && len(p.cfg.TextPlugins) > 0 {
				text := ev.Text
				meta := TextMeta{
					SessionID:  sessionID,
					ProviderID: ev.ProviderID,
					ProfileID:  profileID,
				}
				for _, tp := range p.cfg.TextPlugins {
					if tp == nil {
						continue
					}
					if _, isLLM := tp.(*OpenAIPolishTextPlugin); isLLM {
						continue // never block partials on network LLM calls
					}
					if out, err := tp.Process(ctx, text, meta); err == nil {
						text = out
					}
				}
				ev.Text = text
			}
		}
		onEvent(ev)
	}

	childSess, err := p.cfg.Child.StartSession(ctx, sessionID, wrappedOnEvent)
	if err != nil {
		_ = enc.Close(ctx)
		return nil, fmt.Errorf("vkplugin: pipeline %q start child %q: %w", p.cfg.ID, p.cfg.Child.Manifest().ID, err)
	}

	return &pipelineSession{
		procs:     procs,
		enc:       enc,
		childSess: childSess,
		childSpec: childSpec,
	}, nil
}

type pipelineSession struct {
	mu        sync.Mutex
	procs     []AudioProcessor
	enc       *frameEncoder
	childSess Session
	childSpec AudioSpec
	done      bool
}

func (s *pipelineSession) PushFrame(ctx context.Context, frame EncodedFrame) error {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return nil
	}
	// Accept either PCM16 int16 samples or raw little-endian PCM16 bytes.
	pcm := frame.PCM16
	if len(pcm) == 0 && len(frame.RawBytes) >= 2 {
		pcm = dsp.PCM16BytesToInt16(frame.RawBytes)
	}
	if len(pcm) == 0 {
		s.mu.Unlock()
		return nil
	}
	// Defensive copy so audio plugins never mutate caller-owned slices.
	cur := make([]int16, len(pcm))
	copy(cur, pcm)
	for _, proc := range s.procs {
		cur = proc.Process(cur)
	}
	frames, err := s.enc.Feed(ctx, cur)
	child := s.childSess
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, fr := range frames {
		if err := child.PushFrame(ctx, fr); err != nil {
			return err
		}
	}
	return nil
}

func (s *pipelineSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return nil
	}
	s.done = true
	enc := s.enc
	child := s.childSess
	s.mu.Unlock()

	defer func() { _ = enc.Close(ctx) }()
	tail, err := enc.Flush(ctx)
	if err != nil {
		_ = child.Cancel()
		return err
	}
	for _, fr := range tail {
		if err := child.PushFrame(ctx, fr); err != nil {
			return err
		}
	}
	return child.Finish(ctx)
}

func (s *pipelineSession) Cancel() error {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return nil
	}
	s.done = true
	enc := s.enc
	child := s.childSess
	s.mu.Unlock()

	_ = enc.Close(context.Background())
	return child.Cancel()
}
