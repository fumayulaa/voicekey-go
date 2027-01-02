package main

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
	"github.com/fumayulaa/voicekey-go/pkg/vkprofile"
)

type mockLeafProvider struct {
	id   string
	text string
}

func (m *mockLeafProvider) Manifest() vkplugin.PluginManifest {
	return vkplugin.PluginManifest{
		ID:      m.id,
		Name:    m.id,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Audio:   vkplugin.DefaultSpeechSpec(),
	}
}
func (m *mockLeafProvider) Init(map[string]any, string) error        { return nil }
func (m *mockLeafProvider) Prewarm(context.Context) error            { return nil }
func (m *mockLeafProvider) VerifyAuth(context.Context, string) error { return nil }
func (m *mockLeafProvider) Close() error                             { return nil }
func (m *mockLeafProvider) StartSession(_ context.Context, sid string, onEvent func(vkplugin.TranscriptEvent)) (vkplugin.Session, error) {
	return &mockLeafSession{m: m, sid: sid, onEvent: onEvent}, nil
}

type mockLeafSession struct {
	m       *mockLeafProvider
	sid     string
	onEvent func(vkplugin.TranscriptEvent)
}

func (s *mockLeafSession) PushFrame(context.Context, vkplugin.EncodedFrame) error { return nil }
func (s *mockLeafSession) Cancel() error                                          { return nil }
func (s *mockLeafSession) Finish(context.Context) error {
	if s.onEvent != nil {
		s.onEvent(vkplugin.TranscriptEvent{
			ProviderID: s.m.id,
			SessionID:  s.sid,
			Type:       vkplugin.EventFinal,
			Text:       s.m.text,
			LatencyMS:  10,
		})
	}
	return nil
}

func TestHandleRuntimeEndToEndMultiProfile(t *testing.T) {
	rt := NewHandleRuntime()
	engH, err := rt.CreateEngine(
		t.TempDir(),
		"",
		&mockLeafProvider{id: "doubao", text: "测试分析牌双路"},
		&mockLeafProvider{id: "qwen", text: "测试安卓版极速"},
		&mockLeafProvider{id: "wetype", text: "微信备选"},
	)
	if err != nil {
		t.Fatalf("CreateEngine: %v", err)
	}
	defer rt.CloseEngine(engH)

	listJSON, err := rt.ListProfilesJSON(engH)
	if err != nil {
		t.Fatalf("ListProfilesJSON: %v", err)
	}
	var summaries []vkprofile.ProfileSummary
	if err := json.Unmarshal([]byte(listJSON), &summaries); err != nil {
		t.Fatalf("unmarshal profiles: %v", err)
	}
	if len(summaries) < 4 {
		t.Fatalf("expected >=4 profiles, got %d", len(summaries))
	}

	// Push 200ms of audio bytes (Android AudioRecord / AIDL writePcm format) into privacy_dual.
	pcm := make([]int16, 3200)
	for i := range pcm {
		pcm[i] = int16(math.Sin(2*math.Pi*200*float64(i)/16000.0) * 16000)
	}
	rawBytes := dsp.Int16ToPCM16Bytes(pcm)

	var mu sync.Mutex
	var gotFinal string
	var gotCandidatesJSON string
	sh, err := rt.StartSession(engH, "privacy_dual", "android-1", func(_ int64, kind int32, _, text, payload string) {
		mu.Lock()
		defer mu.Unlock()
		switch kind {
		case EventKindFinal:
			gotFinal = text
		case EventKindCandidates:
			gotCandidatesJSON = payload
		}
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := rt.PushPCM16Bytes(sh, rawBytes); err != nil {
		t.Fatalf("PushPCM16Bytes: %v", err)
	}
	if err := rt.FinishSession(sh); err != nil {
		t.Fatalf("FinishSession: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotFinal != "测试安卓版双路" {
		t.Fatalf("gotFinal = %q, want %q", gotFinal, "测试安卓版双路")
	}
	if gotCandidatesJSON == "" {
		t.Fatalf("expected candidate snapshot JSON for dual-channel quick-switch bar")
	}
}
