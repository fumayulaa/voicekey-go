package controller

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type inspectableBackend struct {
	stubBackend
	frontApp platform.FrontApp
	pasteErr error
}

func (b *inspectableBackend) FrontApplication() platform.FrontApp {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.frontApp.Valid() {
		return b.frontApp
	}
	return platform.FrontApp{Name: "Editor", PID: 1001, Handle: 0xAA01}
}

func (b *inspectableBackend) PasteText(ctx context.Context, s string) error {
	b.mu.Lock()
	err := b.pasteErr
	b.mu.Unlock()
	if err != nil {
		return err
	}
	return b.stubBackend.PasteText(ctx, s)
}

type recordingSession struct {
	mu       sync.Mutex
	frames   []vktypes.EncodedFrame
	canceled bool
	onEvent  func(vktypes.TranscriptEvent)
	id       string
	text     string
}

func (s *recordingSession) PushFrame(_ context.Context, f vktypes.EncodedFrame) error {
	s.mu.Lock()
	s.frames = append(s.frames, f)
	s.mu.Unlock()
	return nil
}

func (s *recordingSession) Finish(context.Context) error {
	if s.onEvent != nil && s.text != "" {
		s.onEvent(vktypes.TranscriptEvent{
			ProviderID: s.id,
			Type:       vktypes.EventFinal,
			Text:       s.text,
		})
	}
	return nil
}

func (s *recordingSession) Cancel() error {
	s.mu.Lock()
	s.canceled = true
	s.mu.Unlock()
	return nil
}

type recordingProvider struct {
	id       string
	spec     vktypes.AudioSpec
	text     string
	mu       sync.Mutex
	lastSess *recordingSession
	onStart  func(onEvent func(vktypes.TranscriptEvent))
}

func (p *recordingProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.id,
		Name:    p.id,
		Version: "1.0.1",
		API:     "v1",
		Kind:    "asr",
		Audio:   p.spec,
	}
}
func (p *recordingProvider) Init(map[string]any, string) error        { return nil }
func (p *recordingProvider) Prewarm(context.Context) error            { return nil }
func (p *recordingProvider) VerifyAuth(context.Context, string) error { return nil }
func (p *recordingProvider) Close() error                             { return nil }
func (p *recordingProvider) StartSession(_ context.Context, _ string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	sess := &recordingSession{id: p.id, text: p.text, onEvent: onEvent}
	p.mu.Lock()
	p.lastSess = sess
	p.mu.Unlock()
	if p.onStart != nil {
		p.onStart(onEvent)
	}
	return sess, nil
}

func TestP1OpusEncodeFailureFailsOnlyOpusProviderWithoutRawPCMFallback(t *testing.T) {
	bk := &inspectableBackend{}
	cap := audio.NewFakeCapture()

	opusProv := &recordingProvider{
		id:   "baidu",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecOpus, SampleRate: 16000, FrameMS: 20},
	}
	pcmProv := &recordingProvider{
		id:   "iflytek",
		text: "讯飞正常输出",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
	}

	ctl := NewController(Config{
		Backend: bk,
		Capture: cap,
		OpusEncode: func(context.Context, vktypes.AudioSpec, []int16) ([]byte, uint32, error) {
			return nil, 0, errors.New("simulated opus failure")
		},
		Providers: []vktypes.Provider{opusProv, pcmProv},
		Settings: Settings{
			PickMode:         true,
			MultiProviderIDs: []string{"baidu", "iflytek"},
		},
	})
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	cap.PushFrame(make([]int16, 320))
	if err := ctl.StopRecording(context.Background()); err != nil {
		t.Fatal(err)
	}

	opusProv.mu.Lock()
	opSess := opusProv.lastSess
	opusProv.mu.Unlock()
	opSess.mu.Lock()
	gotOpusFrames := len(opSess.frames)
	opSess.mu.Unlock()
	if gotOpusFrames != 0 {
		t.Fatalf("expected 0 fabricated raw PCM frames sent to Opus provider on encode error, got %d", gotOpusFrames)
	}

	rows := ctl.Rows()
	if len(rows) != 2 || rows[0].State != RowError || rows[1].State != RowFinal {
		t.Fatalf("expected [RowError, RowFinal], got %+v", rows)
	}
}

func TestP1PrewarmToLiveDeliversLiveFramesAndRejectsDuplicateStart(t *testing.T) {
	bk := &inspectableBackend{}
	cap := audio.NewFakeCapture()
	prov := &recordingProvider{
		id:   "qwen",
		text: "ok",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
	}
	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{prov},
		Settings:  Settings{ActiveProviderID: "qwen"},
	})
	defer ctl.Shutdown()

	// 1. Prewarm pushes 2 frames into preroll ring.
	ctl.Prewarm(context.Background())
	cap.PushFrame(make([]int16, 320))
	cap.PushFrame(make([]int16, 320))

	// 2. StartSession promotes capture sink and drains preroll, then receives 3 live frames.
	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	// Duplicate StartSession while recording must return ErrSessionBusy.
	if err := ctl.StartSession(context.Background(), true); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy on duplicate StartSession, got %v", err)
	}

	cap.PushFrame(make([]int16, 320))
	cap.PushFrame(make([]int16, 320))
	cap.PushFrame(make([]int16, 320))

	prov.mu.Lock()
	sess := prov.lastSess
	prov.mu.Unlock()
	sess.mu.Lock()
	totalFrames := len(sess.frames)
	sess.mu.Unlock()
	if totalFrames != 5 {
		t.Fatalf("expected 2 preroll + 3 live = 5 frames delivered to session, got %d", totalFrames)
	}
}

func TestP1FocusSwitchHaltsDestructiveStreamingBackspaceAndPasteFallback(t *testing.T) {
	bk := &inspectableBackend{
		frontApp: platform.FrontApp{Name: "AppA", PID: 1001, Handle: 0x1111},
	}
	cap := audio.NewFakeCapture()

	var emitFn func(vktypes.TranscriptEvent)
	prov := &recordingProvider{
		id:   "iflytek",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
		onStart: func(onEvent func(vktypes.TranscriptEvent)) {
			emitFn = onEvent
		},
	}

	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{prov},
		Settings: Settings{
			ActiveProviderID: "iflytek",
			StreamTyping:     true,
		},
	})
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	// Partial 1 in original window AppA types "你好世界".
	emitFn(vktypes.TranscriptEvent{ProviderID: "iflytek", Type: vktypes.EventPartial, Text: "你好世界"})
	bk.mu.Lock()
	if bk.typed != "你好世界" || bk.backsp != 0 {
		bk.mu.Unlock()
		t.Fatalf("unexpected initial typing state: typed=%q backsp=%d", bk.typed, bk.backsp)
	}
	// User switches window focus to AppB!
	bk.frontApp = platform.FrontApp{Name: "AppB", PID: 2002, Handle: 0x2222}
	bk.mu.Unlock()

	// ASR shrinks/rewrites partial to "你好Go" (which would normally send 2 Backspaces).
	emitFn(vktypes.TranscriptEvent{ProviderID: "iflytek", Type: vktypes.EventPartial, Text: "你好Go"})
	bk.mu.Lock()
	gotBacksp := bk.backsp
	gotTyped := bk.typed
	bk.mu.Unlock()
	if gotBacksp != 0 || gotTyped != "你好世界" {
		t.Fatalf("expected 0 destructive backspaces after focus switch, got backsp=%d typed=%q", gotBacksp, gotTyped)
	}
	ctl.CancelSession()

	// Also verify PasteText rich-clipboard error falls back to TypeText in non-streaming mode.
	bk2 := &inspectableBackend{
		pasteErr: platform.ErrClipboardRichContentPreserved,
	}
	prov2 := &stubProvider{id: "doubao", name: "Doubao", text: "剪贴板保护回退", spec: vktypes.DefaultSpeechSpec()}
	ctl2 := NewController(Config{
		Backend:   bk2,
		Capture:   cap,
		Providers: []vktypes.Provider{prov2},
		Settings: Settings{
			ActiveProviderID: "doubao",
			StreamTyping:     false,
		},
	})
	defer ctl2.Shutdown()
	if err := ctl2.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := ctl2.StopRecording(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && ctl2.Mode() != ModeIdle {
		time.Sleep(5 * time.Millisecond)
	}
	bk2.mu.Lock()
	typedFallback := bk2.typed
	bk2.mu.Unlock()
	if typedFallback != "剪贴板保护回退" {
		t.Fatalf("expected TypeText fallback when PasteText preserves rich clipboard, got %q", typedFallback)
	}
}
