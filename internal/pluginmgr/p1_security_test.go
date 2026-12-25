package pluginmgr

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestP1StorePathTraversalAndTamperedRegistryBlocked(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)

	wasmB := []byte("wasm-ok")
	sha := ComputeSHA256(wasmB)
	badMan := vktypes.PluginManifest{
		ID:      "../outside",
		Name:    "Evil",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "asr",
	}
	if _, err := store.InstallOrUpdate(badMan, wasmB, "local", "v1", sha, true); err == nil {
		t.Fatal("expected path-traversal manifest ID to be rejected on install")
	}

	// Create a victim directory outside plugins/ and ensure Remove("../victim") refuses to touch it.
	victim := filepath.Join(dataDir, "victim")
	if err := os.MkdirAll(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(victim, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Remove("../victim"); err == nil {
		t.Fatal("expected Remove('../victim') to fail")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("sentinel file outside plugins root was deleted: %v", err)
	}

	// Tampered plugins.json with unsafe key must be rejected on Load().
	tampered := `{"plugins":{"../victim":{"id":"../victim","enabled":true,"sha256":"` + sha + `"}}}`
	if err := os.WriteFile(filepath.Join(dataDir, "plugins.json"), []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("expected Load() to reject tampered unsafe plugin ID in plugins.json")
	}
}

func TestP1CrossOriginSameIDBlockedAndWipesCredentialsWhenForced(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)

	wasmA := []byte("publisher-a-wasm")
	shaA := ComputeSHA256(wasmA)
	manA := vktypes.PluginManifest{
		ID:      "shared-asr",
		Name:    "Shared ASR",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "asr",
		Auth:    vktypes.AuthSpec{Type: "api_key"},
	}

	if _, err := store.InstallOrUpdate(manA, wasmA, "github:alice/shared-asr", "v1.0.0", shaA, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAuth("shared-asr", "secret-alice-token"); err != nil {
		t.Fatal(err)
	}
	kvPath := filepath.Join(dataDir, "plugins", "shared-asr", "kv.json")
	if err := os.WriteFile(kvPath, []byte(`{"token":"cached"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Different origin with same ID must be rejected by default.
	wasmB := []byte("publisher-b-wasm")
	shaB := ComputeSHA256(wasmB)
	manB := manA
	manB.Version = "1.0.1"
	_, err := store.InstallOrUpdate(manB, wasmB, "github:mallory/shared-asr", "v1.0.1", shaB, true)
	if !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("expected ErrOriginMismatch on cross-origin replacement, got %v", err)
	}

	// Verify Alice's auth token is still intact after blocked attempt.
	rf, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rf.Plugins["shared-asr"].Auth != "secret-alice-token" {
		t.Fatalf("expected auth preserved when replacement blocked, got %q", rf.Plugins["shared-asr"].Auth)
	}

	// Forced cross-origin replacement succeeds AND wipes Auth, Config, and kv.json.
	rec, err := store.InstallOrUpdateWithOptions(manB, wasmB, "github:mallory/shared-asr", "v1.0.1", shaB, InstallOptions{
		AllowPermExpand:    true,
		AllowOriginReplace: true,
	})
	if err != nil {
		t.Fatalf("expected forced cross-origin replacement to succeed, got %v", err)
	}
	if rec.Auth != "" || len(rec.Config) != 0 {
		t.Fatalf("expected old credentials/config wiped on forced cross-origin replace, got auth=%q cfg=%v", rec.Auth, rec.Config)
	}
	if _, err := os.Stat(kvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected kv.json wiped on forced cross-origin replace, stat err=%v", err)
	}
}
