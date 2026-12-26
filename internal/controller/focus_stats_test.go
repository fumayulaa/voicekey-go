package controller

import (
	"context"
	"sync"
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestFocusChangeActionDiscardAndPasteAndUtteranceCallback(t *testing.T) {
	t.Run("DiscardClearsPendingAndAllowsNextSession", func(t *testing.T) {
		capDev := audio.NewFakeCapture()
		bk := &inspectableBackend{
			frontApp: platform.FrontApp{
				Name:        "Chrome",
				PID:         2001,
				Handle:      0x2001,
				FocusHandle: 0xB1,
				HasCaret:    true,
			},
		}
		var emitFn func(vktypes.TranscriptEvent)
		prov := &recordingProvider{
			id:   "doubao",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(_ int, _ *recordingSession, onEvent func(vktypes.TranscriptEvent)) {
				emitFn = onEvent
			},
		}
		var outcomes []UtteranceOutcome
		var mu sync.Mutex
		ctl := NewController(Config{
			Backend:   bk,
			Capture:   capDev,
			Providers: []vktypes.Provider{prov},
			Settings: Settings{
				ActiveProviderID:  "doubao",
				StreamTyping:      true,
				FocusChangeAction: FocusChangeDiscard,
			},
			Callbacks: Callbacks{
				OnUtterance: func(out UtteranceOutcome) {
					mu.Lock()
					outcomes = append(outcomes, out)
					mu.Unlock()
				},
			},
		})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		emitFn(vktypes.TranscriptEvent{ProviderID: "doubao", Type: vktypes.EventPartial, Text: "第一句"})
		bk.mu.Lock()
		bk.frontApp.FocusHandle = 0xB2
		bk.mu.Unlock()
		emitFn(vktypes.TranscriptEvent{ProviderID: "doubao", Type: vktypes.EventFinal, Text: "第一句完整内容"})

		if ctl.PendingTranscript() != "" {
			t.Fatalf("FocusChangeDiscard should not leave PendingTranscript, got %q", ctl.PendingTranscript())
		}
		if ctl.Mode() != ModeIdle {
			t.Fatalf("expected ModeIdle after discard, got %s", ctl.Mode())
		}
		// Next session must start immediately without ErrPendingConfirmation.
		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatalf("expected next StartSession to succeed after FocusChangeDiscard, got %v", err)
		}
		ctl.CancelSession()

		mu.Lock()
		defer mu.Unlock()
		if len(outcomes) < 2 {
			t.Fatalf("expected >=2 utterance outcomes (discarded + cancelled), got %+v", outcomes)
		}
		if outcomes[0].Status != "discarded" || outcomes[0].TargetApp != "Chrome" {
			t.Fatalf("expected first outcome discarded in Chrome, got %+v", outcomes[0])
		}
		if outcomes[1].Status != "cancelled" {
			t.Fatalf("expected second outcome cancelled, got %+v", outcomes[1])
		}
	})

	t.Run("PasteDirectlyWithoutSecondaryConfirmation", func(t *testing.T) {
		capDev := audio.NewFakeCapture()
		bk := &inspectableBackend{
			frontApp: platform.FrontApp{
				Name:        "Notepad",
				PID:         3001,
				Handle:      0x3001,
				FocusHandle: 0xC1,
				HasCaret:    true,
			},
		}
		var emitFn func(vktypes.TranscriptEvent)
		prov := &recordingProvider{
			id:   "doubao",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(_ int, _ *recordingSession, onEvent func(vktypes.TranscriptEvent)) {
				emitFn = onEvent
			},
		}
		var outcomes []UtteranceOutcome
		var mu sync.Mutex
		ctl := NewController(Config{
			Backend:   bk,
			Capture:   capDev,
			Providers: []vktypes.Provider{prov},
			Settings: Settings{
				ActiveProviderID:  "doubao",
				StreamTyping:      true,
				FocusChangeAction: FocusChangePaste,
			},
			Callbacks: Callbacks{
				OnUtterance: func(out UtteranceOutcome) {
					mu.Lock()
					outcomes = append(outcomes, out)
					mu.Unlock()
				},
			},
		})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		emitFn(vktypes.TranscriptEvent{ProviderID: "doubao", Type: vktypes.EventPartial, Text: "测试"})
		bk.mu.Lock()
		bk.frontApp.FocusHandle = 0xC2
		bk.mu.Unlock()
		emitFn(vktypes.TranscriptEvent{ProviderID: "doubao", Type: vktypes.EventFinal, Text: "测试直接粘贴"})

		if ctl.PendingTranscript() != "" {
			t.Fatalf("FocusChangePaste should not leave PendingTranscript, got %q", ctl.PendingTranscript())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(outcomes) != 1 || outcomes[0].Status != "committed" || outcomes[0].Text != "测试直接粘贴" {
			t.Fatalf("expected single committed outcome, got %+v", outcomes)
		}
	})
}
