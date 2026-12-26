// Independent review probes for LAB-3856. Copy to internal/controller alongside lab3852_test.go.
// go test -race -count=20 -timeout=45s ./internal/controller -run '^TestReview3852'
package controller

import (
	"context"
	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
	"testing"
	"time"
)

func TestReview3852StaleAutoStop(t *testing.T) {
	r := newReviewRig3852(t, true, Callbacks{})
	r.mic.PushLevel(0.8)
	r.now = r.now.Add(1600 * time.Millisecond)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r.p.lastSess.onPush = func(vktypes.EncodedFrame) { close(entered); <-release }
	go func() { defer close(done); r.mic.PushLevel(0) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("missing silent frame")
	}
	r.c.CancelSession()
	err := r.c.StartSession(context.Background(), false)
	close(release)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if !r.c.IsRecording() || !r.mic.IsRunning() {
		t.Errorf("previous auto-stop stopped new hold: recording=%v mic=%v stopping=%v", r.c.IsRecording(), r.mic.IsRunning(), r.c.IsStopping())
	}
}

type reviewBackend3852 struct {
	inspectableBackend
	entered, release chan struct{}
	target           int
}

func (b *reviewBackend3852) PasteText(ctx context.Context, text string) error {
	if b.entered != nil {
		close(b.entered)
		<-b.release
	}
	b.target = int(b.FrontApplication().PID)
	return b.inspectableBackend.PasteText(ctx, text)
}
func reviewNonStream3852(t *testing.T, b *reviewBackend3852, cb Callbacks) (*Controller, *recordingSession) {
	t.Helper()
	p := &recordingProvider{id: "local", spec: vktypes.DefaultSpeechSpec()}
	s := DefaultSettings()
	s.ActiveProviderID = p.id
	s.StreamTyping = false
	s.FocusChangeAction = FocusChangeConfirm
	c := NewController(Config{Backend: b, Providers: []vktypes.Provider{p}, Capture: audio.NewFakeCapture(), Settings: s, Callbacks: cb})
	t.Cleanup(c.Shutdown)
	b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
	if err := c.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := c.StopRecording(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c, p.lastSess
}

func TestReview3852IdleBeforePaste(t *testing.T) {
	b := &reviewBackend3852{}
	armed, early := false, false
	var c *Controller
	var old *recordingSession
	c, old = reviewNonStream3852(t, b, Callbacks{OnPick: func(s PickSnapshot) {
		if armed && s.Mode == ModeIdle && len(b.pasted) == 0 {
			armed = false
			b.frontApp = platform.FrontApp{Name: "B", PID: 202, Handle: 202, FocusHandle: 2}
			early = c.StartSession(context.Background(), false) == nil
		}
	}})
	armed = true
	old.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "previous"})
	if b.target == 202 || (early && len(b.pasted) != 0) {
		t.Errorf("new session admitted=%v, previous text sent to PID %d: %q", early, b.target, b.pasted)
	}
	if len(b.pasted) == 0 && c.PendingTranscript() == "" {
		t.Error("lost transcript")
	}
}

func TestReview3852DismissDuringConfirm(t *testing.T) {
	b := &reviewBackend3852{entered: make(chan struct{}), release: make(chan struct{})}
	var results []string
	c, old := reviewNonStream3852(t, b, Callbacks{OnUtterance: func(o UtteranceOutcome) { results = append(results, o.Status) }})
	b.frontApp = platform.FrontApp{Name: "B", PID: 202, Handle: 202, FocusHandle: 2}
	old.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "pending"})
	if c.PendingTranscript() == "" {
		t.Fatal("missing pending")
	}
	done := make(chan error, 1)
	go func() { done <- c.ConfirmPendingCommit(context.Background()) }()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		close(b.release)
		t.Fatal("confirm did not reach backend")
	}
	c.DismissPendingCommit()
	close(b.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || (len(b.pasted) > 0 && results[0] != "committed") {
		t.Errorf("one pending result produced %v, pasted=%q", results, b.pasted)
	}
}
