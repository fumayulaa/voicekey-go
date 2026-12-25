package pluginmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestP1StorePathTraversalCaseCollisionAndReservedNamesBlocked(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)

	wasmB := []byte("wasm-ok")
	sha := ComputeSHA256(wasmB)

	for _, unsafeID := range []string{
		"../outside",
		"DemoUpper",
		"DEMO",
		"con",
		"nul.json",
		"com1",
		"trailingdot.",
	} {
		badMan := vktypes.PluginManifest{
			ID:      unsafeID,
			Name:    "Unsafe",
			Version: "1.0.0",
			API:     "v1",
			Kind:    "asr",
		}
		if _, err := store.InstallOrUpdate(badMan, wasmB, "local", "v1", sha, true); err == nil {
			t.Fatalf("expected unsafe/non-canonical manifest ID %q to be rejected on install", unsafeID)
		}
	}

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

	tampered := `{"plugins":{"Demo":{"id":"Demo","enabled":true,"sha256":"` + sha + `"}}}`
	if err := os.WriteFile(filepath.Join(dataDir, "plugins.json"), []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("expected Load() to reject uppercase/non-canonical plugin key in plugins.json")
	}
}

func TestP1CrossOriginReplaceRollbackAndUpdateDirSpoofing(t *testing.T) {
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

	origAlice, err := NewGitHubOrigin("alice/shared-asr")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallOrUpdateWithOptions(manA, wasmA, origAlice.String(), "v1.0.0", shaA, InstallOptions{
		ExplicitOrigin:  origAlice,
		AllowPermExpand: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAuth("shared-asr", "secret-alice-token"); err != nil {
		t.Fatal(err)
	}
	kvPath := filepath.Join(dataDir, "plugins", "shared-asr", "kv.json")
	if err := os.WriteFile(kvPath, []byte(`{"token":"alice-kv"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	wasmB := []byte("publisher-b-wasm")
	shaB := ComputeSHA256(wasmB)
	manB := manA
	manB.Version = "1.0.1"

	// 1. Different GitHub publisher blocked by default.
	if _, err := store.InstallOrUpdate(manB, wasmB, "github:mallory/shared-asr", "v1.0.1", shaB, true); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("expected ErrOriginMismatch on cross-origin replacement, got %v", err)
	}

	// 2. Local directory named "update" MUST NOT bypass origin check.
	if _, err := store.InstallOrUpdate(manB, wasmB, "update", "update", shaB, true); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("expected local source named 'update' to fail ErrOriginMismatch, got %v", err)
	}

	// 3. CLI ENTRYPOINT TEST: An attacker creates a local relative directory named "alice/shared-asr"
	// containing a trojan manifest.json + plugin.wasm and invokes `voicekey plugin add --yes alice/shared-asr`.
	// RunPluginCLI MUST classify existing local directory via NewLocalDirOrigin (Kind="local") and
	// REJECT replacing `github:alice/shared-asr` with ErrOriginMismatch!
	workDir := t.TempDir()
	localSpoofDir := filepath.Join(workDir, "alice", "shared-asr")
	if err := os.MkdirAll(localSpoofDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manB.SHA256 = shaB
	manBytes, _ := json.Marshal(manB)
	if err := os.WriteFile(filepath.Join(localSpoofDir, "manifest.json"), manBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localSpoofDir, "plugin.wasm"), wasmB, 0o644); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	var cliOut bytes.Buffer
	cliErr := RunPluginCLI(context.Background(), []string{"add", "--yes", "alice/shared-asr"}, CLIOptions{
		DataDir: dataDir,
		Stdout:  &cliOut,
		Stderr:  &cliOut,
	})
	if !errors.Is(cliErr, ErrOriginMismatch) {
		t.Fatalf("expected CLI `plugin add alice/shared-asr` with local dir collision to fail ErrOriginMismatch, got %v", cliErr)
	}

	// Verify Alice's credentials and kv.json were untouched by the blocked local directory spoof.
	rfCheck, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rfCheck.Plugins["shared-asr"].Auth != "secret-alice-token" {
		t.Fatalf("expected Alice's auth preserved after blocked local spoof, got %q", rfCheck.Plugins["shared-asr"].Auth)
	}

	// 4. Forced cross-origin replacement A -> B wipes Alice's credentials and kv.json.
	origBob, _ := NewGitHubOrigin("bob/shared-asr")
	recB, err := store.InstallOrUpdateWithOptions(manB, wasmB, origBob.String(), "v1.0.1", shaB, InstallOptions{
		ExplicitOrigin:     origBob,
		AllowPermExpand:    true,
		AllowOriginReplace: true,
	})
	if err != nil {
		t.Fatalf("expected forced cross-origin replacement to succeed, got %v", err)
	}
	if recB.Auth != "" || len(recB.Config) != 0 {
		t.Fatalf("expected Alice credentials wiped on A->B replace, got auth=%q", recB.Auth)
	}
	if _, err := os.Stat(kvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected Alice kv.json wiped on A->B replace, stat err=%v", err)
	}

	// 5. UNVERIFIED ROLLBACK FAIL-CLOSED TEST: If .prev/shared-asr/origin.json is missing or unverified,
	// Rollback MUST refuse fail-closed with ErrUnverifiedRollback (never inheriting Bob's origin/secrets!).
	if err := store.SetAuth("shared-asr", "secret-bob-token"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kvPath, []byte(`{"token":"bob-kv"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	originMetaPath := filepath.Join(dataDir, "plugins", ".prev", "shared-asr", "origin.json")
	savedMeta, err := os.ReadFile(originMetaPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(originMetaPath); err != nil {
		t.Fatal(err)
	}
	if err := store.Rollback("shared-asr"); !errors.Is(err, ErrUnverifiedRollback) {
		t.Fatalf("expected ErrUnverifiedRollback when origin.json is missing, got %v", err)
	}
	// Restore valid origin.json and verify verified cross-origin Rollback wipes Bob's credentials & KV.
	if err := os.WriteFile(originMetaPath, savedMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Rollback("shared-asr"); err != nil {
		t.Fatalf("verified Rollback failed: %v", err)
	}

	rf, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	restored := rf.Plugins["shared-asr"]
	if restored.Auth != "" || len(restored.Config) != 0 {
		t.Fatalf("expected Bob's credentials wiped on cross-origin rollback to A, got auth=%q cfg=%v", restored.Auth, restored.Config)
	}
	if restored.Origin != "github:alice/shared-asr" {
		t.Fatalf("expected restored origin github:alice/shared-asr, got %q", restored.Origin)
	}
	if _, err := os.Stat(kvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected Bob's kv.json wiped on cross-origin rollback, stat err=%v", err)
	}
}

func TestP1DistinctLocalPathsWithCaseOrTrailingSpaceNeverShareOrigin(t *testing.T) {
	base := t.TempDir()
	origUpper, err := NewLocalDirOrigin(filepath.Join(base, "PluginAlpha"))
	if err != nil {
		t.Fatal(err)
	}
	origLower, err := NewLocalDirOrigin(filepath.Join(base, "pluginalpha"))
	if err != nil {
		t.Fatal(err)
	}
	if origUpper.Equal(origLower) {
		t.Fatalf("expected distinct case local paths to produce unequal origins, got %s == %s", origUpper, origLower)
	}

	origPlain, err := NewLocalDirOrigin(filepath.Join(base, "dir-a"))
	if err != nil {
		t.Fatal(err)
	}
	origSpace, err := NewLocalDirOrigin(filepath.Join(base, "dir-a "))
	if err != nil {
		t.Fatal(err)
	}
	if origPlain.Equal(origSpace) {
		t.Fatalf("expected trailing-space directory path not to TrimSpace-collide with plain directory, got %s == %s", origPlain, origSpace)
	}

	// End-to-end CLI verification with two distinct real local directories on disk:
	dataDir := t.TempDir()
	store := NewStore(dataDir)
	dir1 := filepath.Join(base, "PublisherOne")
	dir2 := filepath.Join(base, "PublisherTwo")
	for _, d := range []string{dir1, dir2} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		wasm := []byte("wasm-" + filepath.Base(d))
		man := vktypes.PluginManifest{
			ID:      "local-asr",
			Name:    "Local ASR",
			Version: "1.0.0",
			API:     "v1",
			Kind:    "asr",
			SHA256:  ComputeSHA256(wasm),
			Auth:    vktypes.AuthSpec{Type: "api_key"},
		}
		mb, _ := json.Marshal(man)
		_ = os.WriteFile(filepath.Join(d, "manifest.json"), mb, 0o644)
		_ = os.WriteFile(filepath.Join(d, "plugin.wasm"), wasm, 0o644)
	}

	var out bytes.Buffer
	if err := RunPluginCLI(context.Background(), []string{"add", "--yes", dir1}, CLIOptions{DataDir: dataDir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAuth("local-asr", "secret-dir1"); err != nil {
		t.Fatal(err)
	}
	// Attempting to update or add from dir2 must be blocked with ErrOriginMismatch and preserve secret-dir1!
	if err := RunPluginCLI(context.Background(), []string{"update", dir2}, CLIOptions{DataDir: dataDir, Stdout: &out, Stderr: &out}); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("expected ErrOriginMismatch updating from distinct local dir2, got %v", err)
	}
	rf, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rf.Plugins["local-asr"].Auth != "secret-dir1" {
		t.Fatalf("expected secret-dir1 preserved, got %q", rf.Plugins["local-asr"].Auth)
	}
}
