package ui

import (
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/settings"
)

// TestPickAccountCookieQwenRequiresTicket verifies that a WebView session which
// only carries unrelated/non-login cookies is NOT mistaken for a completed
// login when the mandatory tongyi_sso_ticket is missing.
func TestPickAccountCookieQwenRequiresTicket(t *testing.T) {
	if got, ok := pickAccountCookie(settings.QwenAppLogin.ID, "foo=bar; baz=qux"); ok {
		t.Fatalf("pickAccountCookie accepted cookies without required tongyi_sso_ticket: %q", got)
	}
	// With the required ticket present, the result must be trimmed to only the
	// required cookies and the login must be accepted.
	got, ok := pickAccountCookie(settings.QwenAppLogin.ID, "foo=bar; tongyi_sso_ticket=T1; baz=qux")
	if !ok {
		t.Fatal("pickAccountCookie rejected valid qwenapp cookies")
	}
	if got != "tongyi_sso_ticket=T1" {
		t.Fatalf("pickAccountCookie = %q, want %q", got, "tongyi_sso_ticket=T1")
	}
}

// TestPickAccountCookieBageshuoGroups verifies the two accepted cookie groups
// for youdao/bageshuo and rejects sessions missing the required keys.
func TestPickAccountCookieBageshuoGroups(t *testing.T) {
	// DICT_PERS alone satisfies the bageshuo spec.
	got, ok := pickAccountCookie(settings.BageshuoLogin.ID, "OTHER=x; DICT_PERS=p1")
	if !ok || got != "DICT_PERS=p1" {
		t.Fatalf("pickAccountCookie(bageshuo, DICT_PERS only) = %q, %v; want DICT_PERS=p1, true", got, ok)
	}
	// DICT_SESS + DICT_LOGIN group also satisfies.
	if got, ok := pickAccountCookie(settings.BageshuoLogin.ID, "DICT_SESS=s1; DICT_LOGIN=l1"); !ok || got == "" {
		t.Fatalf("pickAccountCookie(bageshuo, DICT_SESS+DICT_LOGIN) rejected: %q, %v", got, ok)
	}
	// Only a non-login cookie -> must be rejected.
	if got, ok := pickAccountCookie(settings.BageshuoLogin.ID, "OTHER=x"); ok {
		t.Fatalf("pickAccountCookie accepted bageshuo cookies without required keys: %q", got)
	}
}

// TestPickAccountCookieUnknownAccountFallback keeps the legacy permissive
// behaviour for accounts that have no declared login spec.
func TestPickAccountCookieUnknownAccountFallback(t *testing.T) {
	if got, ok := pickAccountCookie("someother", "a=b"); !ok || got != "a=b" {
		t.Fatalf("pickAccountCookie(unknown) = %q, %v; want a=b, true", got, ok)
	}
	if _, ok := pickAccountCookie("someother", "   "); ok {
		t.Fatal("pickAccountCookie(unknown) accepted blank cookie header")
	}
}
