//go:build linux

package platform

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestP1RealLinuxBackendMissingOrFailingHelpersReturnErrorsAndRestoreClipboard(t *testing.T) {
	// 1. Real Wayland linuxBackend with empty PATH: PasteText, TypeText, Backspace, InjectKey MUST all fail (never return nil)!
	emptyBin := t.TempDir()
	t.Setenv("PATH", emptyBin)

	wlBk := &linuxBackend{isWayland: true}
	if err := wlBk.PasteText(context.Background(), "测试文本"); err == nil {
		t.Fatal("expected real Wayland PasteText to return error when wl-copy/wtype/ydotool are missing")
	}
	if err := wlBk.TypeText("测试文本"); err == nil {
		t.Fatal("expected real Wayland TypeText to return error when wtype/ydotool/wl-copy are missing")
	}
	if err := wlBk.Backspace(2); err == nil {
		t.Fatal("expected real Wayland Backspace to return error when wtype/ydotool are missing")
	}
	if err := wlBk.InjectKey(42, true); err == nil {
		t.Fatal("expected real Wayland InjectKey to return error when ydotool is missing")
	}

	// 2. Real X11 linuxBackend (no xconn, empty PATH): PasteText, TypeText, Backspace, InjectKey MUST all fail!
	x11Bk := &linuxBackend{isWayland: false}
	if err := x11Bk.PasteText(context.Background(), "测试文本"); err == nil {
		t.Fatal("expected real X11 PasteText to return error when xclip/xsel/xdotool are missing")
	}
	if err := x11Bk.TypeText("测试文本"); err == nil {
		t.Fatal("expected real X11 TypeText to return error when xdotool/xclip/xsel are missing")
	}
	if err := x11Bk.Backspace(1); err == nil {
		t.Fatal("expected real X11 Backspace to return error when xconn and xdotool are missing")
	}
	if err := x11Bk.InjectKey(37, true); err == nil {
		t.Fatal("expected real X11 InjectKey to return error when xconn is nil")
	}

	// 3. Real Wayland linuxBackend where wl-copy/wl-paste succeed, but wtype exits non-zero (e.g. compositor denies virtual keyboard):
	// PasteText MUST return a non-nil error AND immediately restore the user's original clipboard!
	fakeBin := t.TempDir()
	clipFile := filepath.Join(fakeBin, "clip.txt")
	if err := os.WriteFile(clipFile, []byte("USER_ORIG_CLIP"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeScript := func(name, body string) {
		p := filepath.Join(fakeBin, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeScript("wl-paste", `
if [ "$1" = "--list-types" ]; then
  echo "text/plain;charset=utf-8"
  exit 0
fi
/bin/cat "`+clipFile+`"
`)
	writeScript("wl-copy", `/bin/cat > "`+clipFile+`"`)
	writeScript("wtype", `exit 1`)

	t.Setenv("PATH", fakeBin)
	wlFailKeyBk := &linuxBackend{isWayland: true}
	if err := wlFailKeyBk.PasteText(context.Background(), "PENDING_DICTATION"); err == nil {
		t.Fatal("expected PasteText to return error when wtype exits with status 1")
	}
	restoredBytes, err := os.ReadFile(clipFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(restoredBytes) != "USER_ORIG_CLIP" {
		t.Fatalf("expected original clipboard USER_ORIG_CLIP immediately restored on Ctrl+V injection failure, got %q", string(restoredBytes))
	}
}
