package pluginmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestStoreSHA256DiffPermissionsAndRollback(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)

	v1Wasm := []byte("wasm-v1")
	v1SHA := ComputeSHA256(v1Wasm)
	manV1 := vktypes.PluginManifest{
		ID:      "demo",
		Name:    "Demo",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "asr",
		Net:     vktypes.NetSpec{AllowedHosts: []string{"api.example.com"}},
		Auth:    vktypes.AuthSpec{Type: "api_key"},
	}

	if _, err := store.InstallOrUpdate(manV1, v1Wasm, "local", "v1", "badsha", false); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}
	if _, err := store.InstallOrUpdate(manV1, v1Wasm, "local", "v1", v1SHA, false); err != nil {
		t.Fatal(err)
	}

	// Expanding allowed_hosts silently must be blocked.
	v2Wasm := []byte("wasm-v2")
	v2SHA := ComputeSHA256(v2Wasm)
	manV2Expand := manV1
	manV2Expand.Version = "2.0.0"
	manV2Expand.Net.AllowedHosts = []string{"api.example.com", "evil.example.net"}
	if _, err := store.InstallOrUpdate(manV2Expand, v2Wasm, "local", "v2", v2SHA, false); err == nil {
		t.Fatal("expected permission expansion to be blocked")
	}

	// Same permissions update succeeds and backs up v1 to .prev/.
	manV2Same := manV1
	manV2Same.Version = "2.0.0"
	if _, err := store.InstallOrUpdate(manV2Same, v2Wasm, "local", "v2", v2SHA, false); err != nil {
		t.Fatal(err)
	}

	if err := store.Rollback("demo"); err != nil {
		t.Fatal(err)
	}
	gotB, gotMan, err := store.ReadVerifiedWASM("demo")
	if err != nil {
		t.Fatal(err)
	}
	if string(gotB) != "wasm-v1" || gotMan.Version != "1.0.0" {
		t.Fatalf("rollback mismatch: %q %s", string(gotB), gotMan.Version)
	}
}

func TestMarketplaceSearchAndCLI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []MarketplaceRepo{
				{FullName: "fumayulaa/vk-whisper", Description: "Whisper WASM plugin", HTMLURL: "https://github.com/fumayulaa/vk-whisper", StargazersCount: 42},
			},
		})
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	var stdout bytes.Buffer
	opts := CLIOptions{
		DataDir:     dataDir,
		Stdout:      &stdout,
		Stderr:      &stdout,
		Marketplace: &MarketplaceClient{BaseURL: srv.URL, HTTPClient: srv.Client()},
	}

	if err := RunPluginCLI(context.Background(), []string{"search", "whisper"}, opts); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stdout.Bytes(), []byte("fumayulaa/vk-whisper")) {
		t.Fatalf("expected repo in search output, got %s", stdout.String())
	}

	// Test init + pack + add + list + disable + enable + remove.
	projDir := filepath.Join(t.TempDir(), "myplug")
	if err := RunPluginCLI(context.Background(), []string{"init", projDir, "--lang", "go"}, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "plugin.wasm"), []byte("dummy-wasm"), 0o644); err != nil {
		t.Fatal(err)
	}
	distDir := filepath.Join(t.TempDir(), "dist")
	if err := RunPluginCLI(context.Background(), []string{"pack", projDir, "--out", distDir}, opts); err != nil {
		t.Fatal(err)
	}
	if err := RunPluginCLI(context.Background(), []string{"add", distDir}, opts); err != nil {
		t.Fatal(err)
	}
	if err := RunPluginCLI(context.Background(), []string{"disable", "myplug"}, opts); err != nil {
		t.Fatal(err)
	}
	if err := RunPluginCLI(context.Background(), []string{"enable", "myplug"}, opts); err != nil {
		t.Fatal(err)
	}
	if err := RunPluginCLI(context.Background(), []string{"list"}, opts); err != nil {
		t.Fatal(err)
	}
	if err := RunPluginCLI(context.Background(), []string{"remove", "myplug"}, opts); err != nil {
		t.Fatal(err)
	}
}
