// Package platform provides zero-CGO cross-platform native hooks, keyboard
// simulation, clipboard paste-with-restore, permission checks, and system
// output volume ducking for macOS, Windows, and Linux (X11 & Wayland).
package platform

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"
)

// MagicUserData tags synthetic keyboard events injected by voicekey-go so our
// global keyboard hooks ignore our own output (matches Rust MAGIC = 0x564B_4559, "VKEY").
const MagicUserData = 0x564B4559

// ErrClipboardRichContentPreserved indicates that PasteText refused to overwrite
// non-restorable rich/image clipboard data so the caller can fall back to TypeText.
var ErrClipboardRichContentPreserved = errors.New("platform: clipboard contains non-restorable rich content")

// Modifier bitmask flags shared across all platforms.
const (
	ModCtrl  uint8 = 1 << 0
	ModAlt   uint8 = 1 << 1
	ModShift uint8 = 1 << 2
	ModMeta  uint8 = 1 << 3
	ModFn    uint8 = 1 << 4

	ModMask uint8 = ModCtrl | ModAlt | ModShift | ModMeta
)

// KeyKind classifies a low-level keyboard event.
type KeyKind uint8

const (
	KeyDown KeyKind = iota
	KeyUp
	KeyModifierDown
	KeyModifierUp
)

// Special identifies navigation/selection keys intercepted during Pick mode or recording.
type Special uint8

const (
	SpecialNone Special = iota
	SpecialEscape
	SpecialEnter
	SpecialUp
	SpecialDown
	SpecialDigit0
	SpecialDigit1
	SpecialDigit2
	SpecialDigit3
	SpecialDigit4
	SpecialDigit5
	SpecialDigit6
	SpecialDigit7
	SpecialDigit8
	SpecialDigit9
)

// Digit returns 0..9 if s is a digit special key, or (0, false) otherwise.
func (s Special) Digit() (int, bool) {
	if s >= SpecialDigit0 && s <= SpecialDigit9 {
		return int(s - SpecialDigit0), true
	}
	return 0, false
}

// KeyEvent is a normalized low-level keyboard event delivered to a HookFunc.
type KeyEvent struct {
	Kind   KeyKind
	Code   uint32
	Mods   uint8
	Repeat bool
	Chars  string
}

// HookFunc handles a KeyEvent and returns true if the event should be swallowed.
type HookFunc func(ev KeyEvent) bool

// HoldKey describes an available modifier hold-to-talk key for the current OS.
type HoldKey struct {
	ID   string
	Code uint32
	Name string
}

// FrontApp identifies the foreground application/window at the start of a dictation session.
type FrontApp struct {
	Name     string
	BundleID string
	PID      int
	Handle   uintptr // HWND on Windows, X11 Window ID on X11, 0 elsewhere
}

// Valid reports whether FrontApp carries a verifiable window or process identity.
func (a FrontApp) Valid() bool {
	return a.Handle != 0 || a.PID != 0 || a.BundleID != ""
}

// SameTarget reports whether other still refers to the same foreground window/application.
func (a FrontApp) SameTarget(other FrontApp) bool {
	if !a.Valid() || !other.Valid() {
		return false
	}
	if a.Handle != 0 || other.Handle != 0 {
		return a.Handle != 0 && a.Handle == other.Handle
	}
	if a.PID != 0 || other.PID != 0 {
		if a.PID == 0 || a.PID != other.PID {
			return false
		}
		if a.BundleID != "" && other.BundleID != "" && a.BundleID != other.BundleID {
			return false
		}
		return true
	}
	return a.BundleID != "" && a.BundleID == other.BundleID
}

// CaretRect describes the screen coordinates of the focused text caret.
type CaretRect struct {
	X        float64
	Y        float64
	W        float64
	H        float64
	Physical bool // true on Windows (physical px), false on macOS (logical points)
}

// MicStatus reports OS microphone permission state.
type MicStatus uint8

const (
	MicGranted MicStatus = iota
	MicDenied
	MicUndetermined
)

// Backend is the unified zero-CGO platform capability interface.
type Backend interface {
	// StartHotkeyListener installs the global keyboard hook and calls fn on each event.
	StartHotkeyListener(ctx context.Context, fn HookFunc) error
	// InjectKey injects a single raw virtual key press/release tagged with MagicUserData.
	InjectKey(code uint32, down bool) error
	// Backspace deletes n characters before the caret.
	Backspace(n int) error
	// TypeText injects Unicode text directly without touching the clipboard.
	TypeText(text string) error
	// PasteText saves the clipboard, writes text, triggers paste, and restores the
	// previous clipboard after ~500 ms if unchanged.
	PasteText(ctx context.Context, text string) error
	// IsAccessibilityGranted reports whether global input monitoring/injection is allowed.
	IsAccessibilityGranted() bool
	// RequestAccessibility prompts the OS accessibility permission dialog when supported.
	RequestAccessibility() bool
	// IsSecureInputActive reports whether a password/secure field blocks event taps.
	IsSecureInputActive() bool
	// FrontApplication returns the currently focused application/window if available.
	FrontApplication() FrontApp
	// RestoreFrontApp restores focus to a previously captured FrontApp.
	RestoreFrontApp(app FrontApp) error
	// Caret returns the current text caret rectangle if accessible.
	Caret() (CaretRect, bool)
	// Volume returns the platform system output volume backend.
	Volume() VolumeBackend
}

// DefaultBackend returns the native platform Backend for the current OS.
func DefaultBackend() Backend {
	return newPlatformBackend()
}

// NewTyper constructs a streaming diff Typer bound to b's current foreground application.
func NewTyper(b Backend) *Typer {
	var target FrontApp
	if b != nil {
		target = b.FrontApplication()
	}
	return NewTyperForTarget(b, target)
}

// NewTyperForTarget constructs a streaming diff Typer bound to an explicit target FrontApp.
func NewTyperForTarget(b Backend, target FrontApp) *Typer {
	return &Typer{
		backend:   b,
		targetApp: target,
	}
}

// InjectDiff computes the common-prefix diff between prev and next and applies
// backspaces + suffix injection on b. It returns the backspaces sent and suffix typed.
func InjectDiff(b Backend, prev, next string) (int, string, error) {
	bs, suffix := ComputeDiff(prev, next)
	if bs > 0 {
		if err := b.Backspace(bs); err != nil {
			return bs, suffix, err
		}
	}
	if suffix != "" {
		if err := b.TypeText(suffix); err != nil {
			return bs, suffix, err
		}
	}
	return bs, suffix, nil
}

// KeyName returns a human-readable key label for UI display.
func KeyName(ev KeyEvent) string {
	if _, name, ok := LookupModifier(ev.Code); ok {
		return name
	}
	if name, ok := SpecialKeyName(ev.Code); ok {
		return name
	}
	if trimmed := strings.TrimSpace(ev.Chars); trimmed != "" {
		return strings.ToUpper(trimmed)
	}
	return fmt.Sprintf("#%d", ev.Code)
}

// ModsPrefix formats a modifier mask as platform-idiomatic symbols/prefixes.
func ModsPrefix(m uint8) string {
	var b strings.Builder
	type entry struct {
		flag uint8
		text string
	}
	var table []entry
	if runtime.GOOS == "darwin" {
		table = []entry{
			{ModCtrl, "⌃"},
			{ModAlt, "⌥"},
			{ModShift, "⇧"},
			{ModMeta, "⌘"},
		}
	} else {
		table = []entry{
			{ModCtrl, "Ctrl+"},
			{ModAlt, "Alt+"},
			{ModShift, "Shift+"},
			{ModMeta, "Win+"},
		}
	}
	for _, e := range table {
		if m&e.flag != 0 {
			b.WriteString(e.text)
		}
	}
	return b.String()
}

// PasteRestoreDelay matches VoiceKey's 500ms clipboard restoration wait.
const PasteRestoreDelay = 500 * time.Millisecond
