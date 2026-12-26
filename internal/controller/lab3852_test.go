// Copy to internal/controller and run go test ./internal/controller -run '^TestLAB3852' -v.
// These assertions describe proposed behavior. The reviewed versions fail the regression cases.
// Uses only local test doubles, no microphone, OS keyboard injection or network.
package controller

import (
	"context"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type reviewRig3852 struct {
	c   *Controller
	p   *recordingProvider
	mic *audio.FakeCapture
	b   *stubBackend
	now time.Time
}

func newReviewRig3852(t *testing.T, stream bool, callbacks Callbacks) *reviewRig3852 {
	t.Helper()
	r := &reviewRig3852{p: &recordingProvider{id: "local", spec: vktypes.DefaultSpeechSpec()}, mic: audio.NewFakeCapture(), b: &stubBackend{}, now: time.Unix(1000, 0)}
	s := DefaultSettings()
	s.ActiveProviderID = r.p.id
	s.StreamTyping = stream
	r.c = NewController(Config{Backend: r.b, Capture: r.mic, Providers: []vktypes.Provider{r.p}, Settings: s, Callbacks: callbacks})
	r.c.SetClock(func() time.Time { return r.now }, func(time.Duration) {})
	t.Cleanup(r.c.Shutdown)
	if err := r.c.StartSession(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *reviewRig3852) partial(s string) {
	r.p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventPartial, Text: s})
}

func (r *reviewRig3852) stop(t *testing.T) {
	t.Helper()
	if err := r.c.StopRecording(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !r.c.IsStopping() {
		t.Fatal("expected a pending final")
	}
}

func TestLAB3852Silence(t *testing.T) {
	for _, variant := range []string{"noPartial", "identical", "revised"} {
		t.Run(variant, func(t *testing.T) {
			r := newReviewRig3852(t, true, Callbacks{})
			r.mic.PushLevel(.8)
			if variant != "noPartial" {
				r.partial("今天")
			}
			stoppedMS := 0
			for ms := 20; ms <= 5000; ms += 20 {
				r.now = r.now.Add(20 * time.Millisecond)
				if ms == 1000 || ms == 2000 || ms == 3000 {
					switch variant {
					case "identical":
						r.partial("今天")
					case "revised":
						r.partial(map[int]string{1000: "今天下", 2000: "今天下午", 3000: "今天下午。"}[ms])
					}
				}
				r.mic.PushLevel(0)
				if !r.c.IsRecording() {
					stoppedMS = ms
					break
				}
			}
			t.Logf("stop at %d ms after last voiced frame", stoppedMS)
			if stoppedMS != 1500 {
				t.Errorf("text revisions extended acoustic silence timer, expected 1500 ms")
			}
		})
	}
}

func TestLAB3852AfterStop(t *testing.T) {
	var processing []string
	r := newReviewRig3852(t, true, Callbacks{OnHud: func(s HudSnapshot) {
		if s.Processing {
			processing = append(processing, s.Text)
		}
	}})
	r.partial("开会")
	r.stop(t)
	r.partial("开汇")
	r.partial("开会")
	beforeFinal := r.b.backsp
	r.p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "开会。"})
	t.Logf("processing previews=%q backspaces before final=%d final=%q", processing, beforeFinal, r.c.LastTranscript())
	if beforeFinal != 0 {
		t.Error("interim revisions edited the target after stop")
	}
	if r.c.Mode() != ModeIdle || r.c.LastTranscript() != "开会。" {
		t.Error("final not committed")
	}
}

func TestLAB3852Restart(t *testing.T) {
	for _, variant := range []string{"directTap", "pressTap", "pressHold"} {
		t.Run(variant, func(t *testing.T) {
			r := newReviewRig3852(t, false, Callbacks{})
			r.partial("旧句")
			r.stop(t)
			send := func(kind platform.HotEventKind) {
				t.Helper()
				if err := r.c.HandleHotEvent(context.Background(), platform.HotEvent{Kind: kind}); err != nil {
					t.Fatal(err)
				}
			}
			if variant != "directTap" {
				send(platform.HotPress)
			}
			t.Logf("stopping before trigger=%v", r.c.IsStopping())
			if variant == "pressHold" {
				send(platform.HotLongPress)
			} else {
				send(platform.HotTap)
			}
			r.partial("新句")
			if got := r.c.Rows()[0].Text; got != "新句" {
				t.Errorf("fresh session inherited %q", got)
			}
		})
	}
}

func TestLAB3852CancelBeforePaste(t *testing.T) {
	// Insert a cancellation exactly at the unlocked notification before non-streaming paste.
	var c *Controller
	armed := false
	var outcomes []string
	r := newReviewRig3852(t, false, Callbacks{
		OnPick: func(s PickSnapshot) {
			if armed && s.Mode == ModeSingle {
				armed = false
				c.CancelSession()
			}
		},
		OnUtterance: func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
	})
	c = r.c
	r.stop(t)
	armed = true
	r.p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "旧句"})
	t.Logf("outcomes=%v pasted=%q", outcomes, r.b.pasted)
	if len(r.b.pasted) > 0 || len(outcomes) != 1 || outcomes[0] != "cancelled" {
		t.Error("commit escaped cancellation")
	}
}
