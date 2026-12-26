package controller

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type stubBackend struct {
	mu       sync.Mutex
	pasted   []string
	typed    string
	backsp   int
	restored int
}

func (b *stubBackend) StartHotkeyListener(context.Context, platform.HookFunc) error { return nil }
func (b *stubBackend) InjectKey(uint32, bool) error                                 { return nil }
func (b *stubBackend) Backspace(n int) error {
	b.mu.Lock()
	b.backsp += n
	b.mu.Unlock()
	return nil
}
func (b *stubBackend) TypeText(s string) error {
	b.mu.Lock()
	b.typed += s
	b.mu.Unlock()
	return nil
}
func (b *stubBackend) PasteText(_ context.Context, s string) error {
	b.mu.Lock()
	b.pasted = append(b.pasted, s)
	b.mu.Unlock()
	return nil
}
func (b *stubBackend) IsAccessibilityGranted() bool { return true }
func (b *stubBackend) RequestAccessibility() bool   { return true }
func (b *stubBackend) IsSecureInputActive() bool    { return false }
func (b *stubBackend) FrontApplication() platform.FrontApp {
	return platform.FrontApp{Name: "TestApp", PID: 123}
}
func (b *stubBackend) RestoreFrontApp(platform.FrontApp) error {
	b.mu.Lock()
	b.restored++
	b.mu.Unlock()
	return nil
}
func (b *stubBackend) Caret() (platform.CaretRect, bool) { return platform.CaretRect{}, false }
func (b *stubBackend) Volume() platform.VolumeBackend    { return nil }

type stubSession struct {
	id        string
	sessionID string
	text      string
	onEvent   func(vktypes.TranscriptEvent)
	once      sync.Once
	frames    int
	mu        sync.Mutex
}

func (s *stubSession) PushFrame(context.Context, vktypes.EncodedFrame) error {
	s.mu.Lock()
	s.frames++
	s.mu.Unlock()
	return nil
}
func (s *stubSession) Finish(context.Context) error {
	s.once.Do(func() {
		if s.onEvent != nil {
			s.onEvent(vktypes.TranscriptEvent{
				ProviderID: s.id,
				SessionID:  s.sessionID,
				Type:       vktypes.EventFinal,
				Text:       s.text,
				LatencyMS:  42,
			})
		}
	})
	return nil
}
func (s *stubSession) Cancel() error {
	s.once.Do(func() {})
	return nil
}

type stubProvider struct {
	id   string
	name string
	text string
	spec vktypes.AudioSpec
}

func (p *stubProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.id,
		Name:    p.name,
		Version: "1.0.0",
		API:     "^1",
		Kind:    "asr",
		Builtin: true,
		Enabled: true,
		Audio:   p.spec,
	}
}
func (p *stubProvider) Init(map[string]any, string) error            { return nil }
func (p *stubProvider) Prewarm(context.Context) error                { return nil }
func (p *stubProvider) VerifyAuth(context.Context, string) error     { return nil }
func (p *stubProvider) Close() error                                 { return nil }
func (p *stubProvider) StartSession(_ context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	return &stubSession{
		id:        p.id,
		sessionID: sessionID,
		text:      p.text,
		onEvent:   onEvent,
	}, nil
}

func TestSingleModeWithOpusCallbackAndAutoStop(t *testing.T) {
	bk := &stubBackend{}
	cap := audio.NewFakeCapture()
	var opusCalls int
	var mu sync.Mutex

	p := &stubProvider{
		id:   "doubao",
		name: "Doubao",
		text: "你好世界",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecOpus, SampleRate: 16000, Channels: 1, FrameMS: 20},
	}

	now := time.Unix(2000, 0)
	ctl := NewController(Config{
		Backend: bk,
		Capture: cap,
		OpusEncode: func(_ context.Context, _ vktypes.AudioSpec, _ []int16) ([]byte, uint32, error) {
			mu.Lock()
			opusCalls++
			mu.Unlock()
			return []byte{0x01, 0x02}, 12345, nil
		},
		Providers: []vktypes.Provider{p},
		Settings: Settings{
			ActiveProviderID:  "doubao",
			PostSpeechSilence: 1500 * time.Millisecond,
		},
	})
	ctl.SetClock(func() time.Time { return now }, func(time.Duration) {})
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	cap.PushLevel(0.8)
	now = now.Add(1600 * time.Millisecond)
	cap.PushLevel(0.05)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if ctl.Mode() == ModeIdle {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if ctl.Mode() != ModeIdle {
		t.Fatalf("expected controller to return to Idle, got %s", ctl.Mode())
	}
	bk.mu.Lock()
	pasted := append([]string(nil), bk.pasted...)
	bk.mu.Unlock()
	if len(pasted) != 1 || pasted[0] != "你好世界" {
		t.Fatalf("expected pasted ['你好世界'], got %v", pasted)
	}
	mu.Lock()
	oc := opusCalls
	mu.Unlock()
	if oc == 0 {
		t.Fatal("expected OpusEncodeFunc to be called for Opus provider")
	}
}

func TestPickModeManualChoiceCancelsJevAndRestoresFocus(t *testing.T) {
	bk := &stubBackend{}
	cap := audio.NewFakeCapture()
	p1 := &stubProvider{id: "a", name: "Engine A", text: "alpha", spec: vktypes.DefaultSpeechSpec()}
	p2 := &stubProvider{id: "b", name: "Engine B", text: "beta", spec: vktypes.DefaultSpeechSpec()}

	var slept time.Duration
	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{p1, p2},
		JevPick: func(_ context.Context, _ []CandidateRow) (int, error) {
			time.Sleep(80 * time.Millisecond)
			return 0, nil
		},
		Settings: Settings{
			PickMode:         true,
			MultiProviderIDs: []string{"a", "b"},
			JevEnabled:       true,
			PickGrace:        2500 * time.Millisecond,
		},
	})
	ctl.SetClock(time.Now, func(d time.Duration) { slept = d })
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := ctl.StopRecording(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		rows := ctl.Rows()
		if len(rows) == 2 && rows[0].State == RowFinal && rows[1].State == RowFinal {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// First press of Digit 2 focuses row 2 (index 1) and cancels Jev without premature paste (1:1 VoiceKey parity).
	if err := ctl.HandlePickKey(context.Background(), platform.SpecialDigit2); err != nil {
		t.Fatal(err)
	}
	if ctl.SelectedIndex() != 1 || ctl.Mode() != ModePick {
		t.Fatalf("expected first Digit2 press to focus row 1 in ModePick, got sel=%d mode=%s", ctl.SelectedIndex(), ctl.Mode())
	}
	// Second press of Digit 2 commits the focused row 2 candidate!
	if err := ctl.HandlePickKey(context.Background(), platform.SpecialDigit2); err != nil {
		t.Fatal(err)
	}
	if slept != FocusRestoreDelay {
		t.Fatalf("expected focus restore delay %v, got %v", FocusRestoreDelay, slept)
	}
	bk.mu.Lock()
	defer bk.mu.Unlock()
	if bk.restored != 1 {
		t.Fatalf("expected RestoreFrontApp called once, got %d", bk.restored)
	}
	if len(bk.pasted) != 1 || bk.pasted[0] != "beta" {
		t.Fatalf("expected pasted ['beta'], got %v", bk.pasted)
	}
}
