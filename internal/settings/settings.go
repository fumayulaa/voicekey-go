package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/jev"
)

const (
	CustomHold                      = "custom"
	SoundNone                       = "none"
	LowerSystemVolumePercentMin     = 20
	LowerSystemVolumePercentMax     = 100
	LowerSystemVolumePercentStep    = 5
	LowerSystemVolumePercentDefault = 70
	DefaultSilence                  = 1.5
	SilenceMin                      = 1.0
	SilenceMax                      = 5.0
)

var (
	dataDirMu       sync.RWMutex
	dataDirOverride string
	settingsSaveMu  sync.Mutex
)

// SetDataDir overrides the default cross-platform VoiceKey data directory.
func SetDataDir(dir string) {
	dataDirMu.Lock()
	defer dataDirMu.Unlock()
	dataDirOverride = dir
}

// DataDir returns the cross-platform VoiceKey data directory matching dirs::data_dir()/VoiceKey:
//   - darwin:  ~/Library/Application Support/VoiceKey
//   - windows: %APPDATA%\VoiceKey
//   - linux:   $XDG_DATA_HOME/VoiceKey or ~/.local/share/VoiceKey
func DataDir() string {
	dataDirMu.RLock()
	override := dataDirOverride
	dataDirMu.RUnlock()
	if override != "" {
		_ = os.MkdirAll(override, 0o700)
		return override
	}
	base := ResolvePlatformDataDir(runtime.GOOS)
	dir := filepath.Join(base, "VoiceKey")
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// ResolvePlatformDataDir resolves the OS-specific user data root.
func ResolvePlatformDataDir(goos string) string {
	switch goos {
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, "Library", "Application Support")
		}
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return appData
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, "AppData", "Roaming")
		}
	default:
		if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
			return xdg
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, ".local", "share")
		}
	}
	return os.TempDir()
}

// DataFile returns <DataDir>/<name>.
func DataFile(name string) string {
	return filepath.Join(DataDir(), name)
}

// Shortcut matches app/src-tauri/src/settings.rs Shortcut.
type Shortcut struct {
	Code uint32 `json:"code"`
	Mods uint8  `json:"mods"`
	Name string `json:"name"`
}

// Combo matches app/src-tauri/src/settings.rs Combo.
type Combo struct {
	Codes []uint32 `json:"codes"`
	Name  string   `json:"name"`
}

// RoutingGroup is an optional extension for group/<id> multi-channel routing
// without breaking legacy settings.json compatibility.
type RoutingGroup struct {
	ID       string   `json:"id"`
	Name     string   `json:"name,omitempty"`
	Channels []string `json:"channels"`
}

// FocusChangeAction values control behavior when target focus or cursor changes mid-dictation.
const (
	FocusChangeConfirm = "confirm" // Hold text in HUD for secondary confirmation (default)
	FocusChangeDiscard = "discard" // Discard uninjected text silently without blocking next session
	FocusChangePaste   = "paste"   // Paste directly into current window without secondary confirmation
)

// VoicePrivacyMode values control cloud-bound voiceprint anonymization.
const (
	VoicePrivacyOff      = audio.VoicePrivacyOff
	VoicePrivacyStandard = audio.VoicePrivacyStandard
	VoicePrivacyStrong   = audio.VoicePrivacyStrong
)

// Settings is 100% camelCase JSON compatible with app/src-tauri/src/settings.rs
// and preserves extended desktop fields across round-trip saves.
type Settings struct {
	Channel                  string          `json:"channel"`
	HoldKey                  string          `json:"holdKey"`
	HoldCombo                *Combo          `json:"holdCombo"`
	TapShortcut              *Shortcut       `json:"tapShortcut"`
	Silence                  float64         `json:"silence"`
	SilenceStop              bool            `json:"silenceStop"`
	Streaming                bool            `json:"streaming"`
	LiveText                 bool            `json:"liveText"`
	Mic                      string          `json:"mic"`
	Multi                    []string        `json:"multi"`
	PickPanelStart           string          `json:"pickPanelStart,omitempty"`
	PickPanelLastExpanded    bool            `json:"pickPanelLastExpanded"`
	LastPick                 *string         `json:"lastPick"`
	PickCounts               map[string]int  `json:"pickCounts"`
	SoundEnabled             bool            `json:"soundEnabled"`
	SoundStart               string          `json:"soundStart"`
	SoundProcessing          string          `json:"soundProcessing"`
	SoundError               string          `json:"soundError"`
	Autostart                bool            `json:"autostart"`
	Theme                    string          `json:"theme"`
	AlwaysShowFloat          bool            `json:"alwaysShowFloat"`
	FloatX                   *int            `json:"floatX,omitempty"`
	FloatY                   *int            `json:"floatY,omitempty"`
	LowerSystemVolume        bool            `json:"lowerSystemVolume"`
	LowerSystemVolumePercent int             `json:"lowerSystemVolumePercent"`
	Onboarded                bool            `json:"onboarded"`
	Jev                      jev.Config      `json:"jev"`
	LLM                      json.RawMessage `json:"llm,omitempty"`
	HistoryEnabled           bool            `json:"historyEnabled"`
	HistoryLimit             int             `json:"historyLimit,omitempty"`
	StripPunctuation         bool            `json:"stripPunctuation"`
	AddTrailingSpace         bool            `json:"addTrailingSpace"`
	ForcePasteWithoutTarget  bool            `json:"forcePasteWithoutTarget"`
	FocusChangeAction        string          `json:"focusChangeAction,omitempty"`
	VoicePrivacyMode         string          `json:"voicePrivacyMode,omitempty"`
	RoutingGroups            []RoutingGroup  `json:"routingGroups,omitempty"`
}

// DefaultSettings returns defaults matching settings.rs::Settings::default().
func DefaultSettings() Settings {
	tap := Shortcut{Code: 0xA3, Mods: 0, Name: "右 Ctrl"}
	if runtime.GOOS == "darwin" {
		tap = Shortcut{Code: 54, Mods: 0, Name: "右 ⌘"}
	}
	return Settings{
		Channel:                  "doubao",
		HoldKey:                  "rightAlt",
		HoldCombo:                nil,
		TapShortcut:              &tap,
		Silence:                  DefaultSilence,
		SilenceStop:              true,
		Streaming:                true,
		LiveText:                 true,
		Mic:                      "",
		Multi:                    []string{"doubao", "wetype", "qwen", "baidu", "sogou", "iflytek", "chatterfly"},
		LastPick:                 nil,
		PickCounts:               map[string]int{},
		SoundEnabled:             false,
		SoundStart:               "Tink",
		SoundProcessing:          "Pop",
		SoundError:               "Basso",
		Autostart:                false,
		Theme:                    "system",
		AlwaysShowFloat:          true,
		LowerSystemVolume:        false,
		LowerSystemVolumePercent: LowerSystemVolumePercentDefault,
		Onboarded:                false,
		Jev:                      jev.DefaultConfig(),
		HistoryLimit:             200,
		FocusChangeAction:        FocusChangeConfirm,
		VoicePrivacyMode:         VoicePrivacyStandard,
	}
}

// Sanitize clamps values and restores defaults where invalid.
func (s *Settings) Sanitize() {
	s.Jev.SanitizeSelection()
	if s.Channel == "" {
		s.Channel = "doubao"
	}
	if s.HoldKey == "" {
		s.HoldKey = "rightAlt"
	}
	if s.Silence < SilenceMin {
		s.Silence = SilenceMin
	} else if s.Silence > SilenceMax {
		s.Silence = SilenceMax
	}
	if s.SoundStart == "" {
		s.SoundStart = "Tink"
	}
	if s.SoundProcessing == "" {
		s.SoundProcessing = "Pop"
	}
	if s.SoundError == "" {
		s.SoundError = "Basso"
	}
	if s.Theme == "" {
		s.Theme = "system"
	}
	pct := s.LowerSystemVolumePercent
	if pct < LowerSystemVolumePercentMin {
		pct = LowerSystemVolumePercentMin
	} else if pct > LowerSystemVolumePercentMax {
		pct = LowerSystemVolumePercentMax
	}
	s.LowerSystemVolumePercent = ((pct + LowerSystemVolumePercentStep/2) / LowerSystemVolumePercentStep) * LowerSystemVolumePercentStep
	if s.PickCounts == nil {
		s.PickCounts = map[string]int{}
	}
	if len(s.Multi) < 2 {
		s.Multi = []string{"doubao", "wetype", "qwen", "baidu", "sogou", "iflytek", "chatterfly"}
	}
	if s.HistoryLimit <= 0 {
		s.HistoryLimit = 200
	}
	switch strings.ToLower(strings.TrimSpace(s.FocusChangeAction)) {
	case FocusChangeDiscard:
		s.FocusChangeAction = FocusChangeDiscard
	case FocusChangePaste:
		s.FocusChangeAction = FocusChangePaste
	default:
		s.FocusChangeAction = FocusChangeConfirm
	}
	s.VoicePrivacyMode = audio.NormalizeVoicePrivacyMode(s.VoicePrivacyMode)
}

// RetainedSystemVolumeFraction maps reduction percent to retained fraction (1 - percent/100).
func (s *Settings) RetainedSystemVolumeFraction() float32 {
	return 1.0 - float32(s.LowerSystemVolumePercent)/100.0
}

// HoldDisplayName returns a human-readable label for the configured Hold hotkey.
func (s *Settings) HoldDisplayName() string {
	if strings.EqualFold(s.HoldKey, CustomHold) && s.HoldCombo != nil && s.HoldCombo.Name != "" {
		return s.HoldCombo.Name
	}
	switch strings.ToLower(strings.TrimSpace(s.HoldKey)) {
	case "rightalt", "ralt", "rightoption":
		if runtime.GOOS == "darwin" {
			return "右 ⌥"
		}
		return "右 Alt"
	case "rightctrl", "rctrl":
		return "右 Ctrl"
	case "rightshift", "rshift":
		return "右 Shift"
	case "rightcmd", "rcmd":
		return "右 ⌘"
	case "rightwin", "rwin", "rightsuper", "rsuper":
		return "右 Win"
	case "leftalt", "lalt":
		return "左 Alt"
	case "fn", "globe":
		return "Fn"
	case "f13":
		return "F13"
	default:
		return s.HoldKey
	}
}

// TapDisplayName returns a human-readable label for the configured Tap shortcut.
func (s *Settings) TapDisplayName() string {
	if s.TapShortcut != nil && s.TapShortcut.Name != "" {
		return s.TapShortcut.Name
	}
	if runtime.GOOS == "darwin" {
		return "右 ⌘"
	}
	return "右 Ctrl"
}

// LoadSettings loads settings.json from dir (or DataDir() if dir is empty).
func LoadSettings(dir string) (Settings, error) {
	if dir == "" {
		dir = DataDir()
	}
	s := DefaultSettings()
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.Sanitize()
			return s, nil
		}
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		s.Sanitize()
		return s, err
	}
	s.Sanitize()
	return s, nil
}

// SaveSettings atomically writes settings.json to dir (or DataDir() if dir is empty),
// preserving any unknown/extended top-level JSON keys from an existing settings.json.
func SaveSettings(dir string, s Settings) error {
	if dir == "" {
		dir = DataDir()
	}
	s.Sanitize()
	settingsSaveMu.Lock()
	defer settingsSaveMu.Unlock()
	path := filepath.Join(dir, "settings.json")

	merged := make(map[string]json.RawMessage)
	if existing, err := os.ReadFile(path); err == nil && len(existing) > 0 {
		_ = json.Unmarshal(existing, &merged)
	}
	curBytes, err := json.Marshal(s)
	if err != nil {
		return err
	}
	var curMap map[string]json.RawMessage
	if err := json.Unmarshal(curBytes, &curMap); err != nil {
		return err
	}
	for k, v := range curMap {
		merged[k] = v
	}
	if len(s.RoutingGroups) == 0 {
		delete(merged, "routingGroups")
	}
	return WriteJSONAtomic(path, merged, 0o600)
}

// WriteJSONAtomic writes pretty JSON to a temp file with perm and renames it atomically.
func WriteJSONAtomic(path string, v any, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ReadJSON loads a JSON file into dst.
func ReadJSON(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// LoadCache reads a named provider cache file (e.g., doubao.json, wetype.json).
func LoadCache(dir, name string, dst any) error {
	if dir == "" {
		dir = DataDir()
	}
	return ReadJSON(filepath.Join(dir, name), dst)
}

// SaveCache atomically writes a named provider cache file with 0600 permissions.
func SaveCache(dir, name string, src any) error {
	if dir == "" {
		dir = DataDir()
	}
	return WriteJSONAtomic(filepath.Join(dir, name), src, 0o600)
}

// RemoveCache removes a named provider cache file.
func RemoveCache(dir, name string) error {
	if dir == "" {
		dir = DataDir()
	}
	err := os.Remove(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// LoginSpec mirrors voicekey_core::account::Login.
type LoginSpec struct {
	ID      string
	Page    string
	Domain  string
	Cookies [][]string // Any group fully present satisfies auth.
	EnvName string     // Optional override; defaults to "VOICEKEY_" + strings.ToUpper(ID).
}

var (
	QwenAppLogin = LoginSpec{
		ID:      "qwenapp",
		Page:    "https://www.qianwen.com/",
		Domain:  "qianwen.com",
		Cookies: [][]string{{"tongyi_sso_ticket"}},
		EnvName: "VOICEKEY_QWENAPP",
	}
	BageshuoLogin = LoginSpec{
		ID:      "bageshuo",
		Page:    "https://shared.youdao.com/dict/application/bageshuo-login-h5/index.html",
		Domain:  "youdao.com",
		Cookies: [][]string{{"DICT_PERS"}, {"DICT_SESS", "DICT_LOGIN"}},
		EnvName: "VOICEKEY_BAGESHUO",
	}
)

// Pick parses a Cookie header, devtools key=value lines, or a bare token value
// and retains only the required cookie names defined by spec.
func (l LoginSpec) Pick(input string) (string, error) {
	var names []string
	nameSet := map[string]struct{}{}
	for _, g := range l.Cookies {
		for _, n := range g {
			if _, ok := nameSet[n]; !ok {
				nameSet[n] = struct{}{}
				names = append(names, n)
			}
		}
	}
	s := strings.Trim(strings.TrimSpace(input), `"`)
	var pairs [][2]string
	if strings.Contains(s, "=") {
		pairs = parseCookies(s)
	} else if len(names) > 0 && s != "" {
		pairs = [][2]string{{names[0], s}}
	}
	var kept [][2]string
	keptSet := map[string]struct{}{}
	for _, p := range pairs {
		k, v := p[0], p[1]
		if _, wanted := nameSet[k]; !wanted {
			continue
		}
		if !validCookieValue(v) {
			continue
		}
		if _, dup := keptSet[k]; dup {
			continue
		}
		keptSet[k] = struct{}{}
		kept = append(kept, [2]string{k, v})
	}
	matched := false
	for _, g := range l.Cookies {
		allOK := true
		for _, n := range g {
			if _, ok := keptSet[n]; !ok {
				allOK = false
				break
			}
		}
		if allOK {
			matched = true
			break
		}
	}
	if !matched {
		var wanted []string
		for _, g := range l.Cookies {
			wanted = append(wanted, strings.Join(g, " 与 "))
		}
		return "", fmt.Errorf("missing required cookies: %s", strings.Join(wanted, ", or "))
	}
	parts := make([]string, len(kept))
	for i, p := range kept {
		parts[i] = p[0] + "=" + p[1]
	}
	return strings.Join(parts, "; "), nil
}

func parseCookies(s string) [][2]string {
	var out [][2]string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == '\n' }) {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"`)
		if k != "" && v != "" {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

// RFC 6265 cookie-octet: visible ASCII excluding ", comma, semicolon, backslash.
func validCookieValue(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		b := v[i]
		if b <= 0x20 || b >= 0x7f || b == '"' || b == ',' || b == ';' || b == '\\' {
			return false
		}
	}
	return true
}

// AccountsStore manages atomic 0600 accounts.json with env var precedence.
type AccountsStore struct {
	mu  sync.Mutex
	dir string
}

func NewAccountsStore(dir string) *AccountsStore {
	if dir == "" {
		dir = DataDir()
	}
	return &AccountsStore{dir: dir}
}

func (a *AccountsStore) path() string {
	return filepath.Join(a.dir, "accounts.json")
}

func (a *AccountsStore) loadUnlocked() map[string]string {
	m := map[string]string{}
	b, err := os.ReadFile(a.path())
	if err != nil {
		return m
	}
	_ = json.Unmarshal(b, &m)
	return m
}

// Get returns the normalized cookie/token for spec, checking env precedence first.
func (a *AccountsStore) Get(spec LoginSpec) string {
	envKey := spec.EnvName
	if envKey == "" {
		envKey = "VOICEKEY_" + strings.ToUpper(spec.ID)
	}
	raw := strings.TrimSpace(os.Getenv(envKey))
	if raw == "" {
		a.mu.Lock()
		all := a.loadUnlocked()
		a.mu.Unlock()
		raw = all[spec.ID]
	}
	if len(spec.Cookies) == 0 {
		return raw
	}
	picked, err := spec.Pick(raw)
	if err != nil {
		return ""
	}
	return picked
}

// GetChatterflyToken returns CHATTERFLY_TOKEN env var or stored value.
func (a *AccountsStore) GetChatterflyToken() string {
	if env := strings.TrimSpace(os.Getenv("CHATTERFLY_TOKEN")); env != "" {
		return env
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loadUnlocked()["chatterfly"]
}

// Has returns true if Get(spec) is non-empty.
func (a *AccountsStore) Has(spec LoginSpec) bool {
	return a.Get(spec) != ""
}

// Set atomically writes the credential for id with 0600 permissions; empty string deletes it.
func (a *AccountsStore) Set(id, value string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := a.loadUnlocked()
	if value == "" {
		delete(all, id)
	} else {
		all[id] = value
	}
	return WriteJSONAtomic(a.path(), all, 0o600)
}
