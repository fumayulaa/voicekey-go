// Independent lifecycle checks. Local test doubles only.
// go test -race -count=20 -run '^TestReview3852' ./internal/controller
package controller

import (
	"context"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestReview3852PendingDuringNextPress(t *testing.T) {
	for _, key := range []platform.HotEventKind{platform.HotTap, platform.HotLongPress} {
		name := "tap"
		if key == platform.HotLongPress {
			name = "hold"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			b := &reviewBackend3852{}
			c, old := reviewNonStream3852(t, b, Callbacks{})
			mic := c.capture.(*audio.FakeCapture)
			send := func(k platform.HotEventKind) error { return c.HandleHotEvent(ctx, platform.HotEvent{Kind: k}) }
			if err := send(platform.HotPress); err != nil {
				t.Fatal(err)
			}
			b.frontApp = platform.FrontApp{Name: "B", PID: 202, Handle: 202, FocusHandle: 2}
			old.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "old"})
			if c.PendingTranscript() != "old" {
				t.Fatal("expected pending on target change")
			}
			_ = send(key)
			if key == platform.HotLongPress {
				_ = send(platform.HotRelease)
			}
			if c.IsRecording() || c.PendingTranscript() != "old" {
				t.Fatal("pending lost or new recording started")
			}
			c.DismissPendingCommit()
			if mic.IsRunning() {
				t.Error("mic still running after rejected restart, key up and dismissal")
			}
			mic.PushFrame(taggedFrame(812))
			if err := c.StartSession(ctx, false); err != nil {
				t.Fatal(err)
			}
			sess := c.sessions[0].stream.getSession().(*recordingSession)
			sess.mu.Lock()
			defer sess.mu.Unlock()
			for _, f := range sess.frames {
				if len(f.PCM16) > 0 && f.PCM16[0] == 812 {
					t.Error("next session received audio captured while idle")
				}
			}
		})
	}
}

func TestReview3852PickLosesTargetDuringRestore(t *testing.T) {
	b := &reviewBackend3852{}
	b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
	a := &stubProvider{id: "a", name: "A", text: "first", spec: vktypes.DefaultSpeechSpec()}
	d := &stubProvider{id: "b", name: "B", text: "second", spec: vktypes.DefaultSpeechSpec()}
	c := NewController(Config{Backend: b, Capture: audio.NewFakeCapture(), Providers: []vktypes.Provider{a, d}, Settings: Settings{PickMode: true, MultiProviderIDs: []string{"a", "b"}, FocusChangeAction: FocusChangeConfirm}})
	defer c.Shutdown()
	c.SetClock(time.Now, func(time.Duration) { b.frontApp = platform.FrontApp{Name: "B", PID: 202, Handle: 202, FocusHandle: 2} })
	ctx := context.Background()
	if err := c.StartSession(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := c.StopRecording(ctx); err != nil {
		t.Fatal(err)
	}
	selected := c.Rows()[0].Text
	err := c.ChooseCandidate(ctx, 0)
	if len(b.pasted) != 0 || b.typed != "" || c.PendingTranscript() != selected {
		t.Errorf("focus changed during Pick restore: target=%d pasted=%q typed=%q pending=%q want pending=%q err=%v", b.target, b.pasted, b.typed, c.PendingTranscript(), selected, err)
	}
}
