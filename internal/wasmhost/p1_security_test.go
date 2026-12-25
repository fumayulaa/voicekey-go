package wasmhost

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestP1PathTraversalCaseAndReservedPluginIDValidation(t *testing.T) {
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
		"UpperCase",
		"DEMO",
		"con",
		"nul.wasm",
		"lpt1",
		"trailing.",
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
	if got := IntersectAllowedHosts(nil, []string{"evil.example.com"}, false); len(got) != 0 {
		t.Fatalf("expected empty effective allowlist when host approved none, got %v", got)
	}
	got := IntersectAllowedHosts(
		[]string{"api.good.com", "*.sub.good.com"},
		[]string{"api.good.com", "us.sub.good.com", "evil.attacker.net", "*.good.com"},
		false,
	)
	if len(got) != 2 || got[0] != "api.good.com" || got[1] != "us.sub.good.com" {
		t.Fatalf("unexpected narrowed allowlist: %v", got)
	}
}

func minimalInfiniteLoopWASM() []byte {
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x0f, 0x03,
		0x60, 0x01, 0x7f, 0x01, 0x7f,
		0x60, 0x02, 0x7f, 0x7f, 0x00,
		0x60, 0x00, 0x01, 0x7f,
		0x03, 0x04, 0x03, 0x00, 0x01, 0x02,
		0x05, 0x03, 0x01, 0x00, 0x01,
		0x07, 0x35, 0x04,
		0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00,
		0x08, 'v', 'k', '_', 'a', 'l', 'l', 'o', 'c', 0x00, 0x00,
		0x0a, 'v', 'k', '_', 'd', 'e', 'a', 'l', 'l', 'o', 'c', 0x00, 0x01,
		0x10, 'v', 'k', '_', 's', 'e', 's', 's', 'i', 'o', 'n', '_', 's', 't', 'a', 'r', 't', 0x00, 0x02,
		0x0a, 0x13, 0x03,
		0x04, 0x00, 0x41, 0x10, 0x0b,
		0x02, 0x00, 0x0b,
		0x09, 0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x41, 0x00, 0x0b,
	}
}

// minimalInfiniteInitializeWASM exports `_initialize` ()->() containing an infinite loop
// to verify LoadPlugin enforces a hard startup deadline and never hangs on reactor startup.
func minimalInfiniteInitializeWASM() []byte {
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		// Type section: 3 types: 0:(i32)->(i32), 1:(i32,i32)->(), 2:()->()
		0x01, 0x0e, 0x03,
		0x60, 0x01, 0x7f, 0x01, 0x7f,
		0x60, 0x02, 0x7f, 0x7f, 0x00,
		0x60, 0x00, 0x00,
		// Function section: 3 funcs -> 0, 1, 2
		0x03, 0x04, 0x03, 0x00, 0x01, 0x02,
		// Memory section: 1 page
		0x05, 0x03, 0x01, 0x00, 0x01,
		// Export section: memory, vk_alloc, vk_dealloc, _initialize
		0x07, 0x30, 0x04,
		0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00,
		0x08, 'v', 'k', '_', 'a', 'l', 'l', 'o', 'c', 0x00, 0x00,
		0x0a, 'v', 'k', '_', 'd', 'e', 'a', 'l', 'l', 'o', 'c', 0x00, 0x01,
		0x0b, '_', 'i', 'n', 'i', 't', 'i', 'a', 'l', 'i', 'z', 'e', 0x00, 0x02,
		// Code section:
		0x0a, 0x11, 0x03,
		0x04, 0x00, 0x41, 0x10, 0x0b,
		0x02, 0x00, 0x0b,
		// func 2 (_initialize): loop (empty) br 0 end; end
		0x07, 0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x0b,
	}
}

func TestP1UnresponsiveGuestHonorsStartupAndCallerTimeoutAndClose(t *testing.T) {
	rt, err := NewRuntime(Options{
		DataDir:     t.TempDir(),
		LoadTimeout: 120 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())

	// 1. Infinite loop inside _initialize must time out cleanly even with context.Background().
	t0 := time.Now()
	_, err = rt.LoadPlugin(context.Background(), minimalInfiniteInitializeWASM(), vktypes.PluginManifest{
		ID: "hanginit", Name: "HangInit", Version: "1.0.0", API: "v1", Kind: "asr",
	})
	if err == nil {
		t.Fatal("expected LoadPlugin to fail on infinite-loop _initialize")
	}
	if time.Since(t0) > 2*time.Second {
		t.Fatalf("LoadPlugin took too long to abort _initialize hang: %v", time.Since(t0))
	}

	// 2. Infinite loop inside vk_session_start must honor caller deadline and non-hanging Close().
	prov, err := rt.LoadPlugin(context.Background(), minimalInfiniteLoopWASM(), vktypes.PluginManifest{
		ID: "hangplug", Name: "Hang", Version: "1.0.0", API: "v1", Kind: "asr",
	})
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
	case cerr := <-closeDone:
		if cerr != nil && !errors.Is(cerr, context.Canceled) {
			_ = cerr
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close() hung on unresponsive WASM guest")
	}
}
