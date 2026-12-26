package main

import (
	"path/filepath"
	"testing"
)

func TestShouldHideWindowOnClose(t *testing.T) {
	if !shouldHideWindowOnClose(false, false) {
		t.Fatal("expected non-quitting window close to hide instead of destroy")
	}
	if shouldHideWindowOnClose(true, false) {
		t.Fatal("expected CloseEvent.Quitting=true to allow real close")
	}
	if shouldHideWindowOnClose(false, true) {
		t.Fatal("expected appQuitting=true to allow real close")
	}
	if shouldHideWindowOnClose(true, true) {
		t.Fatal("expected quitting=true to allow real close")
	}
}

func TestStartReplacementProcessFailsForMissingExecutable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist-voicekey-bin")
	if err := startReplacementProcess(missing, []string{"--tray-only"}); err == nil {
		t.Fatalf("expected error when starting nonexistent executable %q", missing)
	}
}

func TestParseDesktopFlagsDebug(t *testing.T) {
	tray, repl, dbg := parseDesktopFlags([]string{"--tray-only", "--replace", "--debug"})
	if !tray || !repl || !dbg {
		t.Fatalf("unexpected flags: tray=%v repl=%v dbg=%v", tray, repl, dbg)
	}
}
