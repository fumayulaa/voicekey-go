package pluginrt

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type fakeProvider struct {
	id      string
	failErr error
	onStart func()
}

func (f *fakeProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{ID: f.id, Name: f.id, Version: "1.0.0", API: "v1", Kind: "asr"}
}
func (f *fakeProvider) Init(_ map[string]any, _ string) error { return nil }
func (f *fakeProvider) Prewarm(_ context.Context) error       { return nil }
func (f *fakeProvider) VerifyAuth(_ context.Context, _ string) error {
	return nil
}
func (f *fakeProvider) StartSession(_ context.Context, sid string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	if f.onStart != nil {
		f.onStart()
	}
	if f.failErr != nil {
		return nil, f.failErr
	}
	if onEvent != nil {
		onEvent(vktypes.TranscriptEvent{ProviderID: f.id, SessionID: sid, Type: vktypes.EventFinal, Text: f.id, LatencyMS: 25})
	}
	return &noopSession{}, nil
}
func (f *fakeProvider) Close() error { return nil }

type noopSession struct{}

func (n *noopSession) PushFrame(_ context.Context, _ vktypes.EncodedFrame) error { return nil }
func (n *noopSession) Finish(_ context.Context) error                            { return nil }
func (n *noopSession) Cancel() error                                             { return nil }

func TestFailoverStrategiesAndCooldown(t *testing.T) {
	reg := NewRegistry()
	now := time.Now()
	reg.nowFn = func() time.Time { return now }

	p1 := &fakeProvider{id: "p1", failErr: errors.New("503 unavailable")}
	p2 := &fakeProvider{id: "p2"}
	if err := reg.Register(p1); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(p2); err != nil {
		t.Fatal(err)
	}

	if err := reg.DefineGroup(GroupSpec{
		ID:           "default",
		Strategy:     StrategyOrder,
		Members:      []GroupMember{{ProviderID: "p1"}, {ProviderID: "p2"}},
		BaseCooldown: 10 * time.Second,
		MaxCooldown:  60 * time.Second,
	}); err != nil {
		t.Fatal(err)
	}

	gp, ok := reg.Get("group/default")
	if !ok {
		t.Fatal("expected group/default")
	}
	var got string
	if _, err := gp.StartSession(context.Background(), "s1", func(ev vktypes.TranscriptEvent) { got = ev.Text }); err != nil {
		t.Fatal(err)
	}
	if got != "p2" {
		t.Fatalf("expected failover to p2, got %q", got)
	}
	h1 := reg.Health("p1")
	if h1.Failures != 1 || !h1.inCooldown(now) {
		t.Fatalf("expected p1 to enter cooldown, got %+v", h1)
	}

	// Smart strategy should prefer faster provider when both healthy.
	p1.failErr = nil
	now = now.Add(2 * time.Minute)
	reg.RecordSuccess("p1", 300)
	reg.RecordSuccess("p2", 20)
	if err := reg.DefineGroup(GroupSpec{
		ID:       "smart",
		Strategy: StrategySmart,
		Members:  []GroupMember{{ProviderID: "p1"}, {ProviderID: "p2"}},
	}); err != nil {
		t.Fatal(err)
	}
	sg, _ := reg.Get("group/smart")
	_, _ = sg.StartSession(context.Background(), "s2", func(ev vktypes.TranscriptEvent) { got = ev.Text })
	if got != "p2" {
		t.Fatalf("expected smart strategy to pick lower-latency p2, got %q", got)
	}

	// Rotate strategy alternates p1 and p2.
	if err := reg.DefineGroup(GroupSpec{
		ID:       "rot",
		Strategy: StrategyRotate,
		Members:  []GroupMember{{ProviderID: "p1"}, {ProviderID: "p2"}},
	}); err != nil {
		t.Fatal(err)
	}
	rg, _ := reg.Get("group/rot")
	var first, second string
	_, _ = rg.StartSession(context.Background(), "r1", func(ev vktypes.TranscriptEvent) { first = ev.Text })
	_, _ = rg.StartSession(context.Background(), "r2", func(ev vktypes.TranscriptEvent) { second = ev.Text })
	if first == second {
		t.Fatalf("expected rotate strategy to alternate, got %q and %q", first, second)
	}
}
