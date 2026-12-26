package controller

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/pluginrt"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type cancelAwareProvider struct {
	id    string
	calls atomic.Int32
}

func (p *cancelAwareProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.id,
		Name:    p.id,
		Version: "1.0.0",
		API:     "^1",
		Kind:    "asr",
		Builtin: true,
		Enabled: true,
		Audio:   vktypes.DefaultSpeechSpec(),
	}
}
func (p *cancelAwareProvider) Init(map[string]any, string) error        { return nil }
func (p *cancelAwareProvider) Prewarm(context.Context) error            { return nil }
func (p *cancelAwareProvider) VerifyAuth(context.Context, string) error { return nil }
func (p *cancelAwareProvider) Close() error                             { return nil }
func (p *cancelAwareProvider) StartSession(ctx context.Context, _ string, _ func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	p.calls.Add(1)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, context.Canceled
}

func TestGroupProviderStopsFailoverAndSkipsPenaltyOnCancel(t *testing.T) {
	reg := pluginrt.NewRegistry()
	p1 := &cancelAwareProvider{id: "p1"}
	p2 := &cancelAwareProvider{id: "p2"}
	if err := reg.Register(p1); err != nil {
		t.Fatalf("Register p1: %v", err)
	}
	if err := reg.Register(p2); err != nil {
		t.Fatalf("Register p2: %v", err)
	}
	if err := reg.DefineGroup(pluginrt.GroupSpec{
		ID:       "test",
		Name:     "Test Group",
		Members:  []pluginrt.GroupMember{{ProviderID: "p1"}, {ProviderID: "p2"}},
		Strategy: pluginrt.StrategyOrder,
	}); err != nil {
		t.Fatalf("DefineGroup: %v", err)
	}
	gp, ok := reg.Get("group/test")
	if !ok {
		t.Fatal("group/test not registered")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := gp.StartSession(ctx, "s1", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if p1.calls.Load() != 0 || p2.calls.Load() != 0 {
		t.Fatalf("expected 0 provider calls when ctx already canceled, got p1=%d p2=%d", p1.calls.Load(), p2.calls.Load())
	}
	if h := reg.Health("p1"); h.Failures > 0 {
		t.Fatalf("expected p1 not penalized on cancel, got Failures=%d", h.Failures)
	}
}

type uxFailingPasteBackend struct {
	mu       sync.Mutex
	frontApp platform.FrontApp
	pasteErr error
	pasted   []string
}

func (b *uxFailingPasteBackend) StartHotkeyListener(context.Context, platform.HookFunc) error {
	return nil
}
func (b *uxFailingPasteBackend) InjectKey(uint32, bool) error { return nil }
func (b *uxFailingPasteBackend) Backspace(int) error          { return nil }
func (b *uxFailingPasteBackend) TypeText(string) error        { return errors.New("type blocked") }
func (b *uxFailingPasteBackend) PasteText(_ context.Context, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pasteErr != nil {
		return b.pasteErr
	}
	b.pasted = append(b.pasted, text)
	return nil
}
func (b *uxFailingPasteBackend) IsAccessibilityGranted() bool { return true }
func (b *uxFailingPasteBackend) RequestAccessibility() bool   { return true }
func (b *uxFailingPasteBackend) IsSecureInputActive() bool    { return false }
func (b *uxFailingPasteBackend) FrontApplication() platform.FrontApp {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.frontApp
}
func (b *uxFailingPasteBackend) RestoreFrontApp(platform.FrontApp) error { return nil }
func (b *uxFailingPasteBackend) Caret() (platform.CaretRect, bool)       { return platform.CaretRect{}, false }
func (b *uxFailingPasteBackend) Volume() platform.VolumeBackend          { return nil }

func TestNonStreamingPasteFailurePreservesPendingTextAndLastTranscript(t *testing.T) {
	prov := &stubProvider{id: "doubao", name: "豆包", text: "你好世界", spec: vktypes.DefaultSpeechSpec()}
	backend := &uxFailingPasteBackend{
		frontApp: platform.FrontApp{PID: 100, Name: "Editor"},
		pasteErr: errors.New("uipi denied"),
	}
	var lastHud HudSnapshot
	var hudMu sync.Mutex
	s := DefaultSettings()
	s.ActiveProviderID = "doubao"
	s.StreamTyping = false
	s.ToastDuration = 0

	ctl := NewController(Config{
		Providers: []vktypes.Provider{prov},
		Capture:   audio.NewFakeCapture(),
		Backend:   backend,
		Settings:  s,
		Callbacks: Callbacks{
			OnHud: func(snap HudSnapshot) {
				hudMu.Lock()
				lastHud = snap
				hudMu.Unlock()
			},
		},
	})
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := ctl.StopRecording(context.Background()); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}
	if got := ctl.PendingTranscript(); got != "你好世界" {
		t.Fatalf("expected PendingTranscript=你好世界 on paste failure, got %q", got)
	}
	if got := ctl.LastTranscript(); got != "你好世界" {
		t.Fatalf("expected LastTranscript=你好世界, got %q", got)
	}
	hudMu.Lock()
	snap := lastHud
	hudMu.Unlock()
	if !snap.PendingConfirm || snap.Err == "" {
		t.Fatalf("expected PendingConfirm=true with visible error, got %+v", snap)
	}
}

func TestNonStreamingFocusChangeHoldsPendingConfirm(t *testing.T) {
	prov := &stubProvider{id: "doubao", name: "豆包", text: "不要错贴", spec: vktypes.DefaultSpeechSpec()}
	backend := &uxFailingPasteBackend{
		frontApp: platform.FrontApp{PID: 100, Name: "Editor"},
	}
	s := DefaultSettings()
	s.ActiveProviderID = "doubao"
	s.StreamTyping = false
	s.ForcePasteWithoutTarget = false

	ctl := NewController(Config{
		Providers: []vktypes.Provider{prov},
		Capture:   audio.NewFakeCapture(),
		Backend:   backend,
		Settings:  s,
	})
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	// Simulate user switching to another app before StopRecording finalizes.
	backend.mu.Lock()
	backend.frontApp = platform.FrontApp{PID: 200, Name: "Terminal"}
	backend.mu.Unlock()

	if err := ctl.StopRecording(context.Background()); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}
	if got := ctl.PendingTranscript(); got != "不要错贴" {
		t.Fatalf("expected PendingTranscript=不要错贴 on focus change, got %q", got)
	}
	backend.mu.Lock()
	pastedCount := len(backend.pasted)
	backend.mu.Unlock()
	if pastedCount != 0 {
		t.Fatalf("expected 0 pastes into wrong window, got %d", pastedCount)
	}
}

type noopVolumeBackend struct {
	mu   sync.Mutex
	snap platform.OutputVolumeSnapshot
}

func (b *noopVolumeBackend) DefaultSnapshot() (platform.OutputVolumeSnapshot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snap.Clone(), true
}
func (b *noopVolumeBackend) Snapshot(_ platform.OutputVolumeSnapshot) (platform.OutputVolumeSnapshot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snap.Clone(), true
}
func (b *noopVolumeBackend) Write(desired, _ platform.OutputVolumeSnapshot) (platform.OutputVolumeSnapshot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.snap = desired.Clone()
	return b.snap.Clone(), true
}

func TestOutputVolumeDuckerBurstToggleNeverDropsRestore(t *testing.T) {
	b := &noopVolumeBackend{
		snap: platform.OutputVolumeSnapshot{
			DeviceID: "default",
			NativeID: 1,
			Values:   []platform.OutputVolumeValue{{Element: 0, Value: 1.0}},
		},
	}
	d := platform.NewOutputVolumeDucker(b, 0.3)
	defer d.Shutdown()
	for i := 0; i < 100; i++ {
		d.SetActive(true)
		d.SetActive(false)
	}
	time.Sleep(150 * time.Millisecond)
	d.Shutdown()
	b.mu.Lock()
	lvl := b.snap.Values[0].Value
	b.mu.Unlock()
	if lvl < 0.99 {
		t.Fatalf("expected volume restored to ~1.0 after burst toggle, got %v", lvl)
	}
}
