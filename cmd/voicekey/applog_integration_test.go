package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/applog"
	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type rawErrProvider struct {
	id  string
	msg string
}

func (p *rawErrProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:   p.id,
		Name: "RawErrMock",
	}
}
func (p *rawErrProvider) Init(_ map[string]any, _ string) error       { return nil }
func (p *rawErrProvider) Prewarm(_ context.Context) error             { return nil }
func (p *rawErrProvider) VerifyAuth(_ context.Context, _ string) error { return nil }
func (p *rawErrProvider) Close() error                                { return nil }
func (p *rawErrProvider) StartSession(_ context.Context, sid string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	return &rawErrSession{providerID: p.id, sessionID: sid, msg: p.msg, onEvent: onEvent}, nil
}

type rawErrSession struct {
	providerID string
	sessionID  string
	msg        string
	onEvent    func(vktypes.TranscriptEvent)
	once       sync.Once
}

func (s *rawErrSession) PushFrame(_ context.Context, _ vktypes.EncodedFrame) error { return nil }
func (s *rawErrSession) Finish(_ context.Context) error {
	s.once.Do(func() {
		s.onEvent(vktypes.TranscriptEvent{
			ProviderID: s.providerID,
			SessionID:  s.sessionID,
			Type:       vktypes.EventError,
			Message:    s.msg,
		})
	})
	return nil
}
func (s *rawErrSession) Cancel() error { return nil }

type noopBackend struct{}

func (noopBackend) StartHotkeyListener(context.Context, platform.HookFunc) error { return nil }
func (noopBackend) InjectKey(uint32, bool) error                                 { return nil }
func (noopBackend) TypeText(string) error                                        { return nil }
func (noopBackend) Backspace(int) error                                          { return nil }
func (noopBackend) PasteText(context.Context, string) error                      { return nil }
func (noopBackend) IsAccessibilityGranted() bool                                 { return true }
func (noopBackend) RequestAccessibility() bool                                   { return true }
func (noopBackend) IsSecureInputActive() bool                                    { return false }
func (noopBackend) FrontApplication() platform.FrontApp                          { return platform.FrontApp{Name: "TestApp", PID: 1} }
func (noopBackend) RestoreFrontApp(platform.FrontApp) error                      { return nil }
func (noopBackend) Caret() (platform.CaretRect, bool)                            { return platform.CaretRect{}, false }
func (noopBackend) Volume() platform.VolumeBackend                               { return nil }

// TestRealControllerProviderErrorRedactedInRuntimeAndOfflineLogs reproduces
// Codex review Blocker #1 end-to-end: a provider emits EventError with a raw
// secret token -> controller populates UtteranceOutcome.ErrorCode -> main.go's
// logUtteranceOutcome writes to voicekey.log -> verify zero secret leakage on
// disk and in applog.ReadLogs().
func TestRealControllerProviderErrorRedactedInRuntimeAndOfflineLogs(t *testing.T) {
	dir := t.TempDir()
	secret := "REVIEW_FAKE_SECRET_3868"
	rawMsg := "doubao upstream failed: https://openspeech.example/ws?token=" + secret

	lg := applog.Open(applog.Options{
		Dir:   dir,
		Debug: true,
		Build: applog.BuildInfo{Version: AppVersion, Commit: "test", BootID: "b-e2e", PID: 10},
	})

	done := make(chan controller.UtteranceOutcome, 1)
	cap := audio.NewFakeCapture()
	ctl := controller.NewController(controller.Config{
		Backend:   noopBackend{},
		Capture:   cap,
		Providers: []vktypes.Provider{&rawErrProvider{id: "doubao", msg: rawMsg}},
		Settings: controller.Settings{
			ActiveProviderID:    "doubao",
			SilenceStopDisabled: true,
			StreamTyping:        false,
			ToastDuration:       50 * time.Millisecond,
		},
		Callbacks: controller.Callbacks{
			OnUtterance: func(out controller.UtteranceOutcome) {
				logUtteranceOutcome(lg, out)
				select {
				case done <- out:
				default:
				}
			},
		},
	})

	ctx := context.Background()
	if err := ctl.StartSession(ctx, true); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	pcm := make([]int16, audio.FrameSamples)
	for i := range pcm {
		pcm[i] = 6000
	}
	cap.PushFrame(pcm)
	if err := ctl.StopRecording(ctx); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}

	select {
	case out := <-done:
		if out.Status != "failed" {
			t.Fatalf("expected failed outcome, got %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnUtterance")
	}

	lg.Close(2 * time.Second)

	diskBytes, err := os.ReadFile(filepath.Join(dir, applog.LogFileName))
	if err != nil {
		t.Fatalf("ReadFile voicekey.log: %v", err)
	}
	res, err := applog.ReadLogs(applog.ReadLogsOptions{Dir: dir, Lines: 50, MinLevel: "DEBUG"})
	if err != nil {
		t.Fatalf("ReadLogs: %v", err)
	}
	offBytes, _ := json.Marshal(res)
	combined := string(diskBytes) + "\n" + string(offBytes)

	if strings.Contains(combined, secret) || strings.Contains(combined, "openspeech.example") {
		t.Fatalf("raw provider error leaked into runtime/offline logs:\n%s", combined)
	}
	if !strings.Contains(string(diskBytes), `"event":"utterance_done"`) || !strings.Contains(string(diskBytes), `"error_code":"provider_error"`) {
		t.Fatalf("expected redacted utterance_done with error_code=provider_error, got:\n%s", string(diskBytes))
	}
}
