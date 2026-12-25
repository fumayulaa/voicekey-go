package wasmhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestSecurityPolicy(t *testing.T) {
	pol := NewSecurityPolicy([]string{"api.example.com", "*.voice.dev"}, false)

	if _, err := pol.ValidateURL("https://api.example.com/v1/asr", false); err != nil {
		t.Fatalf("expected allowed https host, got %v", err)
	}
	if _, err := pol.ValidateURL("wss://us.voice.dev/stream", true); err != nil {
		t.Fatalf("expected allowed wildcard wss host, got %v", err)
	}
	if _, err := pol.ValidateURL("http://api.example.com/v1", false); !errors.Is(err, ErrSchemeNotAllowed) {
		t.Fatalf("expected ErrSchemeNotAllowed, got %v", err)
	}
	if _, err := pol.ValidateURL("https://evil.example.org/x", false); !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("expected ErrHostNotAllowed, got %v", err)
	}

	ipPol := NewSecurityPolicy([]string{"127.0.0.1", "10.0.0.5", "169.254.169.254", "localhost"}, false)
	for _, u := range []string{
		"https://127.0.0.1/a",
		"https://10.0.0.5/a",
		"https://169.254.169.254/latest/meta-data/",
		"https://localhost/a",
	} {
		if _, err := ipPol.ValidateURL(u, false); !errors.Is(err, ErrPrivateIPBlocked) {
			t.Fatalf("expected ErrPrivateIPBlocked for %s, got %v", u, err)
		}
	}
}

func TestKVStoreLimitsAndPersistence(t *testing.T) {
	dir := t.TempDir()
	kv, err := NewKVStore(dir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Set("hello", "world"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "plugins", "demo", "kv.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 mode, got %o", info.Mode().Perm())
	}

	oversized := strings.Repeat("a", MaxKVValueBytes+1)
	if err := kv.Set("big", oversized); !errors.Is(err, ErrKVValueTooLarge) {
		t.Fatalf("expected ErrKVValueTooLarge, got %v", err)
	}

	chunk := strings.Repeat("x", 60*1024)
	var hitTotal bool
	for i := 0; i < 20; i++ {
		if err := kv.Set(strings.Repeat("k", i+1), chunk); errors.Is(err, ErrKVTotalTooLarge) {
			hitTotal = true
			break
		}
	}
	if !hitTotal {
		t.Fatal("expected ErrKVTotalTooLarge when exceeding 1 MiB")
	}

	kv2, err := NewKVStore(dir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := kv2.Get("hello"); !ok || v != "world" {
		t.Fatalf("expected persisted value 'world', got %q (ok=%v)", v, ok)
	}
}

func TestMockWSASREndToEnd(t *testing.T) {
	wasmPath := filepath.Join("..", "..", "examples", "plugins", "mock-ws-asr", "plugin.wasm")
	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		tmpWasm := filepath.Join(t.TempDir(), "plugin.wasm")
		cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", tmpWasm, filepath.Join("..", "..", "examples", "plugins", "mock-ws-asr"))
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
		if out, bErr := cmd.CombinedOutput(); bErr != nil {
			t.Fatalf("build mock-ws-asr plugin.wasm: %v\n%s", bErr, string(out))
		}
		wasmBytes, err = os.ReadFile(tmpWasm)
		if err != nil {
			t.Fatalf("read built mock-ws-asr plugin.wasm: %v", err)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		audioFrames := 0
		for {
			mt, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if mt == websocket.MessageBinary {
				audioFrames++
				if audioFrames == 2 {
					_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"partial","text":"hello"}`))
				}
				continue
			}
			var msg map[string]string
			_ = json.Unmarshal(data, &msg)
			if msg["type"] == "finish" {
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"final","text":"hello world"}`))
				_ = c.Close(websocket.StatusNormalClosure, "ok")
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	dataDir := t.TempDir()
	rt, err := NewRuntime(Options{
		DataDir:               dataDir,
		AllowLocalhostForTest: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())

	man := vktypes.PluginManifest{
		ID:      "mock-ws-asr",
		Name:    "Mock WS ASR",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "asr",
		Audio:   vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
		Net:     vktypes.NetSpec{AllowedHosts: []string{"127.0.0.1"}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	prov, err := rt.LoadPlugin(ctx, wasmBytes, man)
	if err != nil {
		t.Fatalf("LoadPlugin failed: %v", err)
	}
	defer prov.Close()

	if err := prov.Init(map[string]any{"ws_url": wsURL}, ""); err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	var partials, finals []string
	sess, err := prov.StartSession(ctx, "s-1", func(ev vktypes.TranscriptEvent) {
		switch ev.Type {
		case vktypes.EventPartial:
			partials = append(partials, ev.Text)
		case vktypes.EventFinal:
			finals = append(finals, ev.Text)
		case vktypes.EventError:
			t.Errorf("unexpected error event: %+v", ev)
		}
	})
	if err != nil {
		t.Fatalf("StartSession failed: %v", err)
	}

	pcm := make([]int16, 320)
	for i := 0; i < 4; i++ {
		if err := sess.PushFrame(ctx, vktypes.EncodedFrame{Seq: uint32(i + 1), PCM16: pcm}); err != nil {
			t.Fatalf("PushFrame %d failed: %v", i, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := sess.Finish(ctx); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if len(finals) == 0 || finals[0] != "hello world" {
		t.Fatalf("expected final 'hello world', got partials=%v finals=%v", partials, finals)
	}
}
