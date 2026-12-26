package settings

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/jev"
)

func TestSettingsLegacyJSONAndSanitize(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{"channel":"doubao","mic":"","silence":9.5,"lowerSystemVolumePercent":33,"jev":{"mode":"official","key":"test-key"}}`)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings(dir)
	if err != nil {
		t.Fatalf("LoadSettings failed: %v", err)
	}
	if s.Silence != 5.0 {
		t.Fatalf("silence clamped got %v, want 5.0", s.Silence)
	}
	if s.LowerSystemVolumePercent != 35 {
		t.Fatalf("lowerSystemVolumePercent snapped got %d, want 35", s.LowerSystemVolumePercent)
	}
	if math.Abs(float64(s.RetainedSystemVolumeFraction()-0.65)) > 1e-6 {
		t.Fatalf("retained fraction got %v, want 0.65", s.RetainedSystemVolumeFraction())
	}
	if s.Jev.SelectionThreshold != jev.ThresholdTwoThirds || s.Jev.SelectionWaitMS != 2500 {
		t.Fatalf("unexpected jev defaults: %+v", s.Jev)
	}
	if s.SoundEnabled {
		t.Fatal("soundEnabled default should be false")
	}
	s.RoutingGroups = []RoutingGroup{{ID: "fast", Name: "Fast", Channels: []string{"doubao", "sogou"}}}
	if err := SaveSettings(dir, s); err != nil {
		t.Fatalf("SaveSettings failed: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"channel", "holdKey", "silenceStop", "liveText", "lowerSystemVolumePercent", "jev", "routingGroups"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing camelCase key %q in saved settings.json", key)
		}
	}
}

func TestAccountsStoreAtomic0600AndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	store := NewAccountsStore(dir)
	if err := store.Set("qwenapp", "tongyi_sso_ticket=from-file"); err != nil {
		t.Fatal(err)
	}
	if got := store.Get(QwenAppLogin); got != "tongyi_sso_ticket=from-file" {
		t.Fatalf("got %q", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "accounts.json"))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("accounts.json perms got %o, want 600", mode)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "accounts.json.tmp")); !os.IsNotExist(err) {
		t.Fatal("temp file should be cleaned up after atomic rename")
	}
	t.Setenv("VOICEKEY_QWENAPP", "a=1; tongyi_sso_ticket=from-env; b=2")
	if got := store.Get(QwenAppLogin); got != "tongyi_sso_ticket=from-env" {
		t.Fatalf("env precedence failed, got %q", got)
	}
	t.Setenv("CHATTERFLY_TOKEN", "cf-secret")
	if got := store.GetChatterflyToken(); got != "cf-secret" {
		t.Fatalf("chatterfly env failed, got %q", got)
	}
}

func TestLoginSpecPick(t *testing.T) {
	got, err := BageshuoLogin.Pick("DICT_SESS=s1\nDICT_LOGIN=l1\nOTHER=x")
	if err != nil || got != "DICT_SESS=s1; DICT_LOGIN=l1" {
		t.Fatalf("got %q err=%v", got, err)
	}
	got, err = BageshuoLogin.Pick("v2|pers|token")
	if err != nil || got != "DICT_PERS=v2|pers|token" {
		t.Fatalf("got %q err=%v", got, err)
	}
	if _, err := BageshuoLogin.Pick("DICT_SESS=onlyone"); err == nil {
		t.Fatal("expected error for incomplete cookie group")
	}
}

func TestResolvePlatformDataDir(t *testing.T) {
	if got := ResolvePlatformDataDir("darwin"); got == "" {
		t.Fatal("empty darwin data dir")
	}
	if got := ResolvePlatformDataDir("linux"); got == "" {
		t.Fatal("empty linux data dir")
	}
	if got := ResolvePlatformDataDir("windows"); got == "" {
		t.Fatal("empty windows data dir")
	}
}

func TestSaveSettingsPreservesExtendedKeysAndBooleanFalseToggle(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{"channel":"all","addTrailingSpace":true,"pickPanelLastExpanded":true,"llm":{"enabled":true,"model":"gpt-4o-mini"}}`)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AddTrailingSpace || !cfg.PickPanelLastExpanded {
		t.Fatal("expected initial true booleans")
	}
	cfg.AddTrailingSpace = false
	cfg.PickPanelLastExpanded = false
	if err := SaveSettings(dir, cfg); err != nil {
		t.Fatal(err)
	}
	cfg2, err := LoadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.AddTrailingSpace || cfg2.PickPanelLastExpanded {
		t.Fatalf("expected false booleans persisted after toggle-off, got addTrailing=%v expanded=%v", cfg2.AddTrailingSpace, cfg2.PickPanelLastExpanded)
	}
	afterRaw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if !strings.Contains(string(afterRaw), `"gpt-4o-mini"`) {
		t.Fatalf("expected extended llm JSON key preserved, got: %s", string(afterRaw))
	}
}
