package vkbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
	"github.com/fumayulaa/voicekey-go/pkg/vkprofile"
)

type fakeProvider struct {
	id         string
	name       string
	partialOut string
	finalOut   string
	cancelled  atomic.Int32
	pushed     atomic.Int64
}

func (f *fakeProvider) Manifest() vkplugin.PluginManifest {
	return vkplugin.PluginManifest{
		ID:      f.id,
		Name:    f.name,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Enabled: true,
		Audio:   vkplugin.DefaultSpeechSpec(),
	}
}
func (f *fakeProvider) Init(map[string]any, string) error   { return nil }
func (f *fakeProvider) Prewarm(context.Context) error       { return nil }
func (f *fakeProvider) VerifyAuth(context.Context, string) error { return nil }
func (f *fakeProvider) Close() error                        { return nil }
func (f *fakeProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vkplugin.TranscriptEvent)) (vkplugin.Session, error) {
	return &fakeSession{p: f, sessionID: sessionID, onEvent: onEvent}, nil
}

type fakeSession struct {
	p         *fakeProvider
	sessionID string
	onEvent   func(vkplugin.TranscriptEvent)
	mu        sync.Mutex
	sentPart  bool
}

func (s *fakeSession) PushFrame(_ context.Context, f vkplugin.EncodedFrame) error {
	s.p.pushed.Add(int64(len(f.PCM16)))
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sentPart && s.p.partialOut != "" {
		s.sentPart = true
		s.onEvent(vkplugin.TranscriptEvent{
			Type:       vkplugin.EventPartial,
			ProviderID: s.p.id,
			SessionID:  s.sessionID,
			Text:       s.p.partialOut,
		})
	}
	return nil
}

func (s *fakeSession) Finish(context.Context) error {
	s.onEvent(vkplugin.TranscriptEvent{
		Type:       vkplugin.EventFinal,
		ProviderID: s.p.id,
		SessionID:  s.sessionID,
		Text:       s.p.finalOut,
		LatencyMS:  123,
	})
	return nil
}

func (s *fakeSession) Cancel() error {
	s.p.cancelled.Add(1)
	return nil
}

func newTestEngine(t *testing.T) (*vkprofile.Engine, *fakeProvider, *fakeProvider) {
	t.Helper()
	p1 := &fakeProvider{id: "doubao", name: "豆包", partialOut: "你好", finalOut: "你好世界。"}
	p2 := &fakeProvider{id: "qwen", name: "千问", partialOut: "你好", finalOut: "你好世界"}
	bundle := vkprofile.Bundle{
		Version:       1,
		ActiveProfile: "dual",
		Profiles: []vkprofile.Profile{
			{
				ID:   "dual",
				Name: "双路测试",
				ASR: vkprofile.NodeSpec{
					Type:     "parallel",
					Selector: "primary",
					Children: []vkprofile.NodeSpec{
						{Type: "provider", ProviderID: "doubao"},
						{Type: "provider", ProviderID: "qwen"},
					},
				},
			},
			{
				ID:   "fast",
				Name: "单路测试",
				ASR:  vkprofile.NodeSpec{Type: "provider", ProviderID: "qwen"},
			},
		},
	}
	eng, err := vkprofile.NewEngine(vkprofile.EngineOptions{
		SkipBuiltins:   true,
		ExtraProviders: []vkplugin.Provider{p1, p2},
		Bundle:         &bundle,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return eng, p1, p2
}

func TestValidateLoopbackAndTokenPersistence(t *testing.T) {
	if err := ValidateLoopbackAddr("0.0.0.0:18766"); err == nil {
		t.Fatalf("expected error for 0.0.0.0")
	}
	if err := ValidateLoopbackAddr("192.168.1.2:18766"); err == nil {
		t.Fatalf("expected error for LAN IP")
	}
	if err := ValidateLoopbackAddr("127.0.0.1:18766"); err != nil {
		t.Fatalf("unexpected error for 127.0.0.1: %v", err)
	}

	tokPath := filepath.Join(t.TempDir(), "bridge_token")
	tok1, err := LoadOrCreateToken(tokPath)
	if err != nil {
		t.Fatalf("LoadOrCreateToken: %v", err)
	}
	if len(tok1) != 64 {
		t.Fatalf("expected 64 hex chars, got %d", len(tok1))
	}
	info, err := os.Stat(tokPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perms, got %o", info.Mode().Perm())
	}
	tok2, err := LoadOrCreateToken(tokPath)
	if err != nil || tok2 != tok1 {
		t.Fatalf("expected stable token reload, got %q vs %q (err=%v)", tok2, tok1, err)
	}
}

func TestBridgeAuthProfilesWSAndOneShotIdleGC(t *testing.T) {
	eng, p1, p2 := newTestEngine(t)
	defer eng.Close()

	const token = "0123456789abcdef0123456789abcdef"
	var persisted atomic.Int32
	var gcRan atomic.Int32

	srv, err := Start(Config{
		Addr:        "127.0.0.1:0",
		Token:       token,
		Engine:      eng,
		IdleGCDelay: 80 * time.Millisecond,
		OnPersistBundle: func([]byte) {
			persisted.Add(1)
		},
		OnIdleGC: func() {
			gcRan.Add(1)
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close(context.Background())

	baseURL := "http://" + srv.Addr()

	// 1. Unauthorized HTTP request must be rejected with 401.
	resp, err := http.Get(baseURL + "/v1/health")
	if err != nil {
		t.Fatalf("GET health unauth: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. Unauthorized WS dial must fail.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if c, _, err := websocket.Dial(ctx, "ws://"+srv.Addr()+"/v1/ws", nil); err == nil {
		c.CloseNow()
		t.Fatalf("expected WS dial without token to fail")
	}

	// 3. Authenticated health + profiles + profile switch.
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/profiles", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET profiles failed: err=%v status=%v", err, resp)
	}
	var profResp struct {
		ActiveProfile string                     `json:"active_profile"`
		Profiles      []vkprofile.ProfileSummary `json:"profiles"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&profResp)
	resp.Body.Close()
	if profResp.ActiveProfile != "dual" || len(profResp.Profiles) != 2 {
		t.Fatalf("unexpected profiles response: %+v", profResp)
	}

	// Switch profile to fast then back to dual.
	postReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/profile", bytes.NewBufferString(`{"profile_id":"fast"}`))
	postReq.Header.Set(TokenHeader, token)
	resp, err = http.DefaultClient.Do(postReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST profile failed: err=%v", err)
	}
	resp.Body.Close()
	if eng.ActiveProfileID() != "fast" || persisted.Load() != 1 {
		t.Fatalf("expected active=fast persisted=1, got %q persisted=%d", eng.ActiveProfileID(), persisted.Load())
	}

	postReq2, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/profile", bytes.NewBufferString(`{"profile_id":"dual"}`))
	postReq2.Header.Set(TokenHeader, token)
	resp, err = http.DefaultClient.Do(postReq2)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST profile back to dual failed: err=%v", err)
	}
	resp.Body.Close()

	// 4. Full raw PCM16 binary WebSocket session.
	wsHdr := http.Header{}
	wsHdr.Set(TokenHeader, token)
	conn, _, err := websocket.Dial(ctx, "ws://"+srv.Addr()+"/v1/ws", &websocket.DialOptions{
		HTTPHeader:      wsHdr,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		t.Fatalf("WS dial auth: %v", err)
	}
	defer conn.CloseNow()

	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"start","session_id":"test-1"}`)); err != nil {
		t.Fatalf("send start: %v", err)
	}

	// Read "started".
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read started: %v", err)
	}
	var started map[string]any
	_ = json.Unmarshal(raw, &started)
	if started["type"] != "started" || started["profile_id"] != "dual" {
		t.Fatalf("unexpected started msg: %s", string(raw))
	}

	// Stream two raw 16kHz/16bit/mono PCM frames (no gzip!).
	pcmFrame := make([]byte, 3200) // 100ms
	if err := conn.Write(ctx, websocket.MessageBinary, pcmFrame); err != nil {
		t.Fatalf("send pcm 1: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, pcmFrame); err != nil {
		t.Fatalf("send pcm 2: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"stop"}`)); err != nil {
		t.Fatalf("send stop: %v", err)
	}

	var gotPartial, gotFinal, gotDone bool
	var finalText string
	for !gotDone {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("ws read loop: %v", err)
		}
		var ev map[string]any
		_ = json.Unmarshal(msg, &ev)
		switch ev["type"] {
		case "partial":
			gotPartial = true
		case "final":
			gotFinal = true
			finalText, _ = ev["text"].(string)
		case "done":
			gotDone = true
		}
	}
	if !gotPartial || !gotFinal || finalText != "你好世界。" {
		t.Fatalf("unexpected ws flow: partial=%v final=%v text=%q", gotPartial, gotFinal, finalText)
	}
	if p1.pushed.Load() == 0 || p2.pushed.Load() == 0 {
		t.Fatalf("expected PCM pushed to both dual providers: p1=%d p2=%d", p1.pushed.Load(), p2.pushed.Load())
	}

	// 5. Verify /v1/last captures final text + dual candidates.
	lastReq, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/last", nil)
	lastReq.Header.Set(TokenHeader, token)
	resp, err = http.DefaultClient.Do(lastReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/last failed: err=%v", err)
	}
	var last LastUtterance
	_ = json.NewDecoder(resp.Body).Decode(&last)
	resp.Body.Close()
	if !last.HasUtterance || last.FinalText != "你好世界。" || len(last.Candidates) < 2 {
		t.Fatalf("unexpected /v1/last: %+v", last)
	}

	// 6. Verify one-shot idle GC fires ONCE and does not repeat.
	time.Sleep(250 * time.Millisecond)
	if got := gcRan.Load(); got != 1 {
		t.Fatalf("expected one-shot idle GC to run exactly once, got %d", got)
	}
	if srv.ActiveSessions() != 0 {
		t.Fatalf("expected 0 active sessions, got %d", srv.ActiveSessions())
	}
}
