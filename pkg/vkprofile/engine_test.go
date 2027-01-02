package vkprofile_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
	"github.com/fumayulaa/voicekey-go/pkg/vkprofile"
)

type stubASR struct {
	id    string
	text  string
	codec vkplugin.AudioCodec
	fail  bool
}

func (s *stubASR) Manifest() vkplugin.PluginManifest {
	spec := vkplugin.DefaultSpeechSpec()
	if s.codec != "" {
		spec.Codec = s.codec
	}
	return vkplugin.PluginManifest{
		ID:      s.id,
		Name:    s.id,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Audio:   spec,
	}
}

func (s *stubASR) Init(map[string]any, string) error        { return nil }
func (s *stubASR) Prewarm(context.Context) error            { return nil }
func (s *stubASR) VerifyAuth(context.Context, string) error { return nil }
func (s *stubASR) Close() error                             { return nil }
func (s *stubASR) StartSession(_ context.Context, sid string, onEvent func(vkplugin.TranscriptEvent)) (vkplugin.Session, error) {
	return &stubSession{s: s, sid: sid, onEvent: onEvent}, nil
}

type stubSession struct {
	s       *stubASR
	sid     string
	onEvent func(vkplugin.TranscriptEvent)
}

func (st *stubSession) PushFrame(context.Context, vkplugin.EncodedFrame) error { return nil }
func (st *stubSession) Cancel() error                                          { return nil }
func (st *stubSession) Finish(context.Context) error {
	if st.onEvent == nil {
		return nil
	}
	if st.s.fail {
		st.onEvent(vkplugin.TranscriptEvent{
			ProviderID: st.s.id,
			SessionID:  st.sid,
			Type:       vkplugin.EventError,
			Retryable:  true,
			Message:    "simulated failure",
		})
		return nil
	}
	st.onEvent(vkplugin.TranscriptEvent{
		ProviderID: st.s.id,
		SessionID:  st.sid,
		Type:       vkplugin.EventFinal,
		Text:       st.s.text,
		LatencyMS:  12,
	})
	return nil
}

func testPCM(samples int) []int16 {
	out := make([]int16, samples)
	for i := range out {
		tm := float64(i) / float64(dsp.SampleRate)
		out[i] = int16(math.Sin(2*math.Pi*220*tm) * 14000)
	}
	return out
}

func TestDefaultBundleAndNestedProfileRef(t *testing.T) {
	eng, err := vkprofile.NewEngine(vkprofile.EngineOptions{
		SkipBuiltins: true,
		ExtraProviders: []vkplugin.Provider{
			&stubASR{id: "doubao", codec: vkplugin.CodecOpus, text: "voicekey分析牌测试"},
			&stubASR{id: "qwen", codec: vkplugin.CodecPCM16, text: "voicekey安卓版测试"},
			&stubASR{id: "wetype", codec: vkplugin.CodecOpus, text: "微信兜底"},
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	profiles := eng.ListProfiles()
	if len(profiles) != 4 {
		t.Fatalf("expected 4 default profiles, got %d", len(profiles))
	}
	if eng.ActiveProfileID() != "privacy_dual" {
		t.Fatalf("active profile = %q, want privacy_dual", eng.ActiveProfileID())
	}

	// Run nested profile_ref ("polish_dual" wraps "privacy_dual" and adds SpaceCJKASCII!)
	ctx := context.Background()
	var got string
	sess, err := eng.StartSession(ctx, "polish_dual", "s1", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal {
			got = ev.Text
		}
	})
	if err != nil {
		t.Fatalf("StartSession(polish_dual): %v", err)
	}
	_ = sess.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: testPCM(960)})
	_ = sess.Finish(ctx)

	if got != "voicekey 安卓版测试" {
		t.Fatalf("polish_dual result = %q, want %q", got, "voicekey 安卓版测试")
	}

	// Hot-switch active profile to fast_qwen and embed entire Engine as a single vkplugin.Provider!
	if err := eng.SetActiveProfile("fast_qwen"); err != nil {
		t.Fatalf("SetActiveProfile: %v", err)
	}
	embeddedPlugin := eng.AsProvider("")
	var gotFast string
	s2, err := embeddedPlugin.StartSession(ctx, "s2", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal {
			gotFast = ev.Text
		}
	})
	if err != nil {
		t.Fatalf("embeddedPlugin.StartSession: %v", err)
	}
	_ = s2.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: testPCM(640)})
	_ = s2.Finish(ctx)
	if gotFast != "voicekey安卓版测试" {
		t.Fatalf("embedded fast_qwen = %q, want %q", gotFast, "voicekey安卓版测试")
	}
}

func TestCycleDetectionRejectsCyclicProfileRef(t *testing.T) {
	cyclic := `{
		"version": 1,
		"activeProfile": "a",
		"profiles": [
			{"id": "a", "name": "A", "asr": {"type": "profile_ref", "profileRef": "b"}},
			{"id": "b", "name": "B", "asr": {"type": "profile_ref", "profileRef": "a"}}
		]
	}`
	_, err := vkprofile.ParseBundleJSON([]byte(cyclic))
	if err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatalf("expected cyclic error, got: %v", err)
	}
}

func TestMultiProfileHotReloadWithOpenAIEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"text": "magpie自定义通道识别成功"})
	}))
	defer srv.Close()

	eng, err := vkprofile.NewEngine(vkprofile.EngineOptions{
		SkipBuiltins: true,
		ExtraProviders: []vkplugin.Provider{
			&stubASR{id: "doubao", fail: true},
			&stubASR{id: "qwen", fail: true},
			&stubASR{id: "wetype", text: "wetype"},
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	customBundle := vkprofile.Bundle{
		Version:       1,
		ActiveProfile: "hybrid_failover",
		OpenAIEndpoints: map[string]vkplugin.OpenAIASRConfig{
			"magpie": {
				BaseURL: srv.URL,
				APIKey:  "sk-demo",
				Model:   "stepaudio-2.5",
			},
		},
		Profiles: []vkprofile.Profile{
			{
				ID:   "hybrid_failover",
				Name: "混合灾备（失败切Magpie）",
				ASR: vkprofile.NodeSpec{
					Type: "failover",
					Children: []vkprofile.NodeSpec{
						{
							Type: "parallel",
							Children: []vkprofile.NodeSpec{
								{Type: "provider", ProviderID: "doubao"},
								{Type: "provider", ProviderID: "qwen"},
							},
						},
						{Type: "provider", ProviderID: "openai:magpie"},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(customBundle)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := eng.ApplyBundleJSON(raw); err != nil {
		t.Fatalf("ApplyBundleJSON: %v", err)
	}

	var mu sync.Mutex
	var finalText string
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, err := eng.StartSession(ctx, "", "hybrid-1", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal {
			mu.Lock()
			finalText = ev.Text
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	_ = sess.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: testPCM(640)})
	_ = sess.Finish(ctx)

	mu.Lock()
	got := finalText
	mu.Unlock()
	if got != "magpie自定义通道识别成功" {
		t.Fatalf("hybrid failover = %q, want %q", got, "magpie自定义通道识别成功")
	}
}
