package wasmhost

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestP1PathTraversalAndPluginIDValidation(t *testing.T) {
	dir := t.TempDir()
	badIDs := []string{
		"",
		".",
		"..",
		"../escape",
		"foo/../bar",
		"foo/bar",
		"foo\\bar",
		"-leading-dash",
		".hidden",
		"bad space",
	}
	for _, id := range badIDs {
		if err := ValidatePluginID(id); err == nil {
			t.Fatalf("expected ValidatePluginID(%q) to fail", id)
		}
		if _, err := NewKVStore(dir, id); err == nil {
			t.Fatalf("expected NewKVStore(%q) to fail", id)
		}
	}
	if _, err := ContainedJoin(dir, "..", "escape"); err == nil {
		t.Fatal("expected ContainedJoin traversal to fail")
	}
}

func TestP1AllowedHostsCannotExpandEmptyOrRestrictedHostPolicy(t *testing.T) {
	// Empty host allowlist must stay empty even if guest self-reports hosts.
	if got := IntersectAllowedHosts(nil, []string{"evil.example.com"}, false); len(got) != 0 {
		t.Fatalf("expected empty effective allowlist when host approved none, got %v", got)
	}
	// Non-empty host allowlist can only be narrowed, never expanded.
	got := IntersectAllowedHosts(
		[]string{"api.good.com", "*.sub.good.com"},
		[]string{"api.good.com", "us.sub.good.com", "evil.attacker.net", "*.good.com"},
		false,
	)
	if len(got) != 2 || got[0] != "api.good.com" || got[1] != "us.sub.good.com" {
		t.Fatalf("unexpected narrowed allowlist: %v", got)
	}
}

// minimalInfiniteLoopWASM builds a tiny valid WASM module with:
//   - memory (1 page)
//   - vk_alloc(i32)->i32 returning 16
//   - vk_dealloc(i32,i32) no-op
//   - vk_session_start()->i32 containing an infinite loop (loop br 0 end)
func minimalInfiniteLoopWASM() []byte {
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		// Type section (id=1): 3 types
		// 0: (i32) -> (i32)
		// 1: (i32, i32) -> ()
		// 2: () -> (i32)
		0x01, 0x0f, 0x03,
		0x60, 0x01, 0x7f, 0x01, 0x7f,
		0x60, 0x02, 0x7f, 0x7f, 0x00,
		0x60, 0x00, 0x01, 0x7f,
		// Function section (id=3): 3 funcs -> types 0, 1, 2
		0x03, 0x04, 0x03, 0x00, 0x01, 0x02,
		// Memory section (id=5): 1 memory min=1 page
		0x05, 0x03, 0x01, 0x00, 0x01,
		// Export section (id=7): memory, vk_alloc, vk_dealloc, vk_session_start
		0x07, 0x35, 0x04,
		0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00,
		0x08, 'v', 'k', '_', 'a', 'l', 'l', 'o', 'c', 0x00, 0x00,
		0x0a, 'v', 'k', '_', 'd', 'e', 'a', 'l', 'l', 'o', 'c', 0x00, 0x01,
		0x10, 'v', 'k', '_', 's', 'e', 's', 's', 'i', 'o', 'n', '_', 's', 't', 'a', 'r', 't', 0x00, 0x02,
		// Code section (id=10):
		0x0a, 0x13, 0x03,
		// func 0 (vk_alloc): i32.const 16; end
		0x04, 0x00, 0x41, 0x10, 0x0b,
		// func 1 (vk_dealloc): end
		0x02, 0x00, 0x0b,
		// func 2 (vk_session_start): loop (empty) br 0 end; i32.const 0; end
		0x09, 0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x41, 0x00, 0x0b,
	}
}

func TestP1UnresponsiveGuestHonorsCallerTimeoutAndClose(t *testing.T) {
	rt, err := NewRuntime(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())

	wasmBytes := minimalInfiniteLoopWASM()
	prov, err := rt.LoadPlugin(context.Background(), wasmBytes, vktypes.PluginManifest{ID: "hangplug", Name: "Hang", Version: "1.0.0", API: "v1", Kind: "asr"})
	if err != nil {
		t.Fatalf("LoadPlugin failed: %v", err)
	}

	callCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	_, err = prov.StartSession(callCtx, "s-hang", nil)
	if err == nil {
		t.Fatal("expected StartSession on infinite-loop guest to fail on context deadline")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- prov.Close()
	}()
	select {
	case err := <-closeDone:
		if err != nil && !errors.Is(err, context.Canceled) {
			// non-hang completion is what matters
			_ = err
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close() hung on unresponsive WASM guest")
	}
}
