//go:build linux

package platform

import (
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestP1WaylandPortalResponseValidation(t *testing.T) {
	gotPath := portalExpectedRequestPath(":1.245", "vk_create_99")
	wantPath := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/1_245/vk_create_99")
	if gotPath != wantPath {
		t.Fatalf("got request path %q, want %q", gotPath, wantPath)
	}

	if _, err := parsePortalSessionHandle(map[string]dbus.Variant{}); err == nil {
		t.Fatal("expected missing session_handle to fail")
	}
	sh, err := parsePortalSessionHandle(map[string]dbus.Variant{
		"session_handle": dbus.MakeVariant(dbus.ObjectPath("/org/freedesktop/portal/desktop/session/1_245/vk_1")),
	})
	if err != nil || sh == "" {
		t.Fatalf("expected valid session_handle, got %q err=%v", sh, err)
	}

	if _, err := parsePortalBoundShortcuts(map[string]dbus.Variant{}); err == nil {
		t.Fatal("expected missing shortcuts list to fail")
	}
	ids, err := parsePortalBoundShortcuts(map[string]dbus.Variant{
		"shortcuts": dbus.MakeVariant([][]any{
			{portalShortcutHoldID, map[string]dbus.Variant{}},
			{portalShortcutTapID, map[string]dbus.Variant{}},
		}),
	})
	if err != nil || len(ids) != 2 {
		t.Fatalf("expected 2 bound shortcuts, got %v err=%v", ids, err)
	}
}
