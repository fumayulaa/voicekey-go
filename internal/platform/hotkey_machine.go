package platform

import (
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TapThreshold separates a quick tap from a hold-to-talk press (matches hotkey.rs).
const TapThreshold = 300 * time.Millisecond

// HotEventKind enumerates events emitted by the hotkey state machine.
type HotEventKind uint8

const (
	HotPress HotEventKind = iota
	HotLongPress
	HotRelease
	HotTap
	HotCancel
	HotEscape
	HotPick
	HotRecorded
	HotRecordedHold
)

// Shortcut represents a tap shortcut (either a single modifier or mods+key).
type Shortcut struct {
	Code uint32 `json:"code"`
	Mods uint8  `json:"mods"`
	Name string `json:"name"`
}

// IsModifier reports whether the shortcut is a standalone modifier tap.
func (s Shortcut) IsModifier() bool {
	if s.Mods != 0 {
		return false
	}
	_, _, ok := LookupModifier(s.Code)
	return ok
}

// Combo represents a recorded hold-to-talk key combination.
type Combo struct {
	Codes []uint32 `json:"codes"`
	Name  string   `json:"name"`
}

// Chord is the compiled runtime representation of a multi-key hold combination.
type Chord struct {
	Mods []uint32
	Key  uint32
	HasK bool
}

// HotEvent is emitted by HotkeyMachine to the controller.
type HotEvent struct {
	Kind         HotEventKind
	Pick         Special
	Recorded     *Shortcut
	RecordedHold *Combo
}

// HotkeyConfig configures hold and tap triggers for HotkeyMachine.
type HotkeyConfig struct {
	Hold  uint32
	Chord *Chord
	Tap   *Shortcut
}

// SetHold compiles a list of key codes into either a single Hold modifier or a Chord.
func (c *HotkeyConfig) SetHold(codes []uint32) {
	c.Hold = 0
	c.Chord = nil
	if len(codes) == 0 {
		return
	}
	if len(codes) == 1 {
		if _, _, ok := LookupModifier(codes[0]); ok {
			c.Hold = codes[0]
			return
		}
	}
	var mods []uint32
	var key uint32
	var hasK bool
	for _, code := range codes {
		if _, _, ok := LookupModifier(code); ok {
			mods = append(mods, code)
		} else if !hasK {
			key = code
			hasK = true
		}
	}
	c.Chord = &Chord{Mods: mods, Key: key, HasK: hasK}
}

// DefaultHotkeyConfig returns the platform's default Hold (Right Alt / Right Option)
// and Tap (Right Command on macOS, Right Ctrl on Windows/Linux) configuration.
func DefaultHotkeyConfig() HotkeyConfig {
	return ResolveHotkeyConfig("rightAlt", nil, nil)
}

func normalizeHoldKeyAlias(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	switch norm {
	case "rightalt", "rightoption", "ralt":
		return "ralt"
	case "rightctrl", "rctrl":
		return "rctrl"
	case "rightshift", "rshift":
		return "rshift"
	case "rightcmd", "rcmd":
		return "rcmd"
	case "rightwin", "rwin":
		return "rwin"
	case "rightsuper", "rsuper":
		return "rsuper"
	case "leftalt", "leftoption", "lalt":
		return "lalt"
	case "fn", "globe":
		return "fn"
	default:
		return norm
	}
}

// ResolveHoldKeyCode resolves a logical holdKey ID (supporting both camelCase settings IDs
// such as "rightAlt", "rightCtrl", "rightShift" and short aliases "ralt", "rctrl", "rshift")
// to the active OS virtual keycode.
func ResolveHoldKeyCode(holdID string) (uint32, bool) {
	norm := normalizeHoldKeyAlias(holdID)
	keys := AvailableHoldKeys()
	for _, k := range keys {
		if normalizeHoldKeyAlias(k.ID) == norm {
			return k.Code, true
		}
	}
	if norm == "rcmd" || norm == "rwin" || norm == "rsuper" {
		for _, k := range keys {
			switch normalizeHoldKeyAlias(k.ID) {
			case "rcmd", "rwin", "rsuper":
				return k.Code, true
			}
		}
	}
	for _, k := range keys {
		if normalizeHoldKeyAlias(k.ID) == "ralt" {
			return k.Code, true
		}
	}
	if len(keys) > 0 {
		return keys[0].Code, true
	}
	return 0, false
}

func defaultTapShortcut() *Shortcut {
	switch runtime.GOOS {
	case "darwin":
		if code, ok := ResolveHoldKeyCode("rcmd"); ok {
			return &Shortcut{Code: code, Mods: 0, Name: "右 ⌘"}
		}
	default:
		if code, ok := ResolveHoldKeyCode("rctrl"); ok {
			return &Shortcut{Code: code, Mods: 0, Name: "右 Ctrl"}
		}
	}
	return nil
}

// ResolveHotkeyConfig builds a platform-valid HotkeyConfig from persisted user settings,
// normalizing cross-platform default keycodes (e.g. translating Windows 0xA3 Right Ctrl to X11 105 on Linux).
func ResolveHotkeyConfig(holdID string, holdCombo *Combo, tap *Shortcut) HotkeyConfig {
	var cfg HotkeyConfig
	if strings.EqualFold(strings.TrimSpace(holdID), "custom") && holdCombo != nil && len(holdCombo.Codes) > 0 {
		cfg.SetHold(holdCombo.Codes)
	} else if code, ok := ResolveHoldKeyCode(holdID); ok {
		cfg.SetHold([]uint32{code})
	}

	if tap != nil && tap.Code != 0 {
		t := *tap
		if t.Mods == 0 {
			if _, _, ok := LookupModifier(t.Code); !ok && !IsFunctionKey(t.Code) {
				if def := defaultTapShortcut(); def != nil {
					t = *def
				}
			}
		}
		cfg.Tap = &t
	} else {
		cfg.Tap = defaultTapShortcut()
	}
	return cfg
}

// ValidHold reports whether codes form a legal hold-to-talk trigger:
// pure modifier(s), single F-key, or non-Shift modifier + single key.
func ValidHold(codes []uint32) bool {
	if len(codes) == 0 {
		return false
	}
	var keys []uint32
	strongMod := false
	for _, code := range codes {
		if flag, _, ok := LookupModifier(code); ok {
			if flag != ModShift {
				strongMod = true
			}
		} else {
			keys = append(keys, code)
		}
	}
	switch len(keys) {
	case 0:
		return len(codes) > 0
	case 1:
		return IsFunctionKey(keys[0]) || strongMod
	default:
		return false
	}
}

// NormalizeWinLLKey normalizes generic Win32 WH_KEYBOARD_LL modifier virtual-key codes
// (0x10 VK_SHIFT, 0x11 VK_CONTROL, 0x12 VK_MENU) using LLKHF_EXTENDED (0x01) and scanCode,
// and filters out synthetic Left Ctrl (scanCode 0x21D / 0x02xx) injected by Windows AltGr layouts
// right before Right Alt (0xA5), ensuring Right Alt hold and Right Ctrl tap always fire reliably.
func NormalizeWinLLKey(vkCode, scanCode, flags uint32) (normVK uint32, ignore bool) {
	const llkhfExtended uint32 = 0x01
	if (vkCode == 0xA2 || vkCode == 0x11) && (scanCode == 0x21D || (scanCode&0xFF00) == 0x0200) {
		return vkCode, true
	}
	// Remote desktop / software KVM tools (e.g. lan-mouse, CrossDesk, RDP) sometimes omit
	// LLKHF_EXTENDED while preserving the 0xE0 extended prefix in scanCode (0xE01D / 0xE038).
	isExt := (flags&llkhfExtended) != 0 || (scanCode&0xFF00) == 0xE000
	switch vkCode {
	case 0x11: // VK_CONTROL
		if isExt {
			return 0xA3, false // Right Ctrl
		}
		return 0xA2, false // Left Ctrl
	case 0x12: // VK_MENU (Alt)
		if isExt {
			return 0xA5, false // Right Alt
		}
		return 0xA4, false // Left Alt
	case 0x10: // VK_SHIFT
		if (scanCode&0xFF) == 0x36 || isExt {
			return 0xA1, false // Right Shift
		}
		return 0xA0, false // Left Shift
	default:
		return vkCode, false
	}
}

// HotkeyMachine is a 1:1 Go port of VoiceKey's hotkey.rs state machine.
type HotkeyMachine struct {
	mu           sync.Mutex
	cfg          HotkeyConfig
	swallowMods  bool
	replayKey    func(code uint32, down bool)
	emit         func(HotEvent)
	onNavigate   func()
	nowFn        func() time.Time
	scheduleFn   func(d time.Duration, fn func())
	picking       atomic.Bool
	sessionActive atomic.Bool
	recording     atomic.Bool
	recordHold   atomic.Bool
	paused       atomic.Bool
	downCode     uint32
	hasDown      bool
	portalHold   bool
	swallowed    uint32
	hasSwallowed bool
	pressedAt    time.Time
	cancelled    bool
	escCancelled bool
	active       bool
	gen          uint64
	heldSwallow  bool
	tapped       bool

	recPending uint32
	hasRecPend bool
	recMulti   bool
	recHeld    []recKey
	recPeak    []recKey

	heldMods    []uint32
	heldKey     uint32
	hasHeldKey  bool
	chordOn        bool
	chordActive    bool
	chordCancelled bool
}

type recKey struct {
	code uint32
	name string
}

// NewHotkeyMachine constructs a HotkeyMachine preloaded with DefaultHotkeyConfig()
// so default rightAlt hold and rightCtrl/rightCmd tap triggers match immediately.
func NewHotkeyMachine(swallowMods bool, replayKey func(code uint32, down bool), emit func(HotEvent)) *HotkeyMachine {
	return &HotkeyMachine{
		cfg:         DefaultHotkeyConfig(),
		swallowMods: swallowMods,
		replayKey:   replayKey,
		emit:        emit,
		nowFn:       time.Now,
		scheduleFn: func(d time.Duration, fn func()) {
			time.AfterFunc(d, fn)
		},
	}
}

// Config returns a copy of the active HotkeyConfig.
func (m *HotkeyMachine) Config() HotkeyConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

// SetConfig replaces the active hotkey configuration at runtime.
func (m *HotkeyMachine) SetConfig(cfg HotkeyConfig) {
	m.mu.Lock()
	m.cfg = cfg
	m.hasDown = false
	m.portalHold = false
	m.active = false
	m.escCancelled = false
	m.chordOn = false
	m.chordActive = false
	m.chordCancelled = false
	m.heldSwallow = false
	m.gen++
	m.mu.Unlock()
}

// SetPicking enables/disables interception of navigation/digit/Enter/Esc keys.
func (m *HotkeyMachine) SetPicking(v bool) { m.picking.Store(v) }

// SetSessionActive notifies the hotkey machine that a dictation, processing, compare,
// or pending-confirm session is active so Esc is swallowed and force-cancels immediately.
func (m *HotkeyMachine) SetSessionActive(v bool) { m.sessionActive.Store(v) }

// SetRecording puts the machine into shortcut recording mode.
func (m *HotkeyMachine) SetRecording(recording, isHold bool) {
	m.recordHold.Store(isHold)
	m.recording.Store(recording)
	if !recording {
		m.mu.Lock()
		m.hasRecPend = false
		m.recMulti = false
		m.recHeld = nil
		m.recPeak = nil
		m.mu.Unlock()
	}
}

// SetPaused pauses/resumes global hotkey processing.
func (m *HotkeyMachine) SetPaused(v bool) { m.paused.Store(v) }

// SetOnNavigate registers an optional callback invoked whenever the user presses a physical
// cursor/field navigation key (Tab, Arrows, Home/End, PgUp/PgDn, Backspace, Delete) that is
// not swallowed by Pick or shortcut recording, allowing streaming Typer to halt backspaces safely.
func (m *HotkeyMachine) SetOnNavigate(fn func()) {
	m.mu.Lock()
	m.onNavigate = fn
	m.mu.Unlock()
}

// SetClockAndScheduler overrides time and timer scheduling for deterministic unit tests.
func (m *HotkeyMachine) SetClockAndScheduler(now func() time.Time, schedule func(time.Duration, func())) {
	m.mu.Lock()
	if now != nil {
		m.nowFn = now
	}
	if schedule != nil {
		m.scheduleFn = schedule
	}
	m.mu.Unlock()
}

func (m *HotkeyMachine) send(ev HotEvent) {
	if m.emit != nil {
		m.emit(ev)
	}
}

func (m *HotkeyMachine) replay(code uint32, down bool) {
	if m.replayKey != nil {
		m.replayKey(code, down)
	}
}

// Handle processes a single KeyEvent and returns true if it should be swallowed.
func (m *HotkeyMachine) Handle(e KeyEvent) bool {
	if m.recording.Load() && e.Kind != KeyPortalHoldDown && e.Kind != KeyPortalHoldUp && e.Kind != KeyPortalTap {
		m.mu.Lock()
		var out bool
		if m.recordHold.Load() {
			out = m.handleRecordHoldLocked(e)
		} else {
			out = m.handleRecordLocked(e)
		}
		m.mu.Unlock()
		return out
	}

	if e.Kind == KeyDown && m.picking.Load() {
		if sp := LookupSpecial(e.Code); sp != SpecialNone && sp != SpecialEscape {
			m.send(HotEvent{Kind: HotPick, Pick: sp})
			return true
		}
	}

	if m.paused.Load() && !(m.picking.Load() && LookupSpecial(e.Code) == SpecialEscape) {
		return false
	}

	m.mu.Lock()
	var events []HotEvent
	var replays []struct {
		code uint32
		down bool
	}
	emitLater := func(ev HotEvent) {
		events = append(events, ev)
	}
	replayLater := func(code uint32, down bool) {
		replays = append(replays, struct {
			code uint32
			down bool
		}{code, down})
	}

	swallow := m.handleLocked(e, emitLater, replayLater)
	var navFn func()
	if !swallow && e.Kind == KeyDown && IsNavigationKey(e.Code) {
		navFn = m.onNavigate
	}
	m.mu.Unlock()

	if navFn != nil {
		navFn()
	}
	for _, r := range replays {
		m.replay(r.code, r.down)
	}
	for _, ev := range events {
		m.send(ev)
	}
	return swallow
}

func (m *HotkeyMachine) handleLocked(
	e KeyEvent,
	emit func(HotEvent),
	replay func(uint32, bool),
) bool {
	// Direct logical events from Wayland XDG GlobalShortcuts Portal (independent of physical keycodes).
	switch e.Kind {
	case KeyPortalTap:
		emit(HotEvent{Kind: HotTap})
		return true
	case KeyPortalHoldDown:
		if !m.portalHold {
			m.portalHold = true
			m.pressedAt = m.nowFn()
			m.cancelled = false
			m.escCancelled = false
			m.gen++
			gen := m.gen
			emit(HotEvent{Kind: HotPress})
			m.scheduleFn(TapThreshold, func() {
				m.mu.Lock()
				fire := m.gen == gen && m.portalHold && !m.cancelled
				if fire {
					m.active = true
				}
				m.mu.Unlock()
				if fire {
					m.send(HotEvent{Kind: HotLongPress})
				}
			})
		}
		return true
	case KeyPortalHoldUp:
		if m.portalHold {
			m.portalHold = false
			m.gen++
			if m.escCancelled {
				m.escCancelled = false
				m.active = false
			} else if m.active {
				m.active = false
				emit(HotEvent{Kind: HotRelease})
			} else {
				emit(HotEvent{Kind: HotCancel})
			}
		}
		return true
	}

	// Esc force-cancel intercept: runs BEFORE chord/hold handling so pressing Esc while
	// speaking (Hold, PortalHold, Chord, Tap) or processing immediately cancels the session,
	// swallows Esc (both KeyDown and paired KeyUp), and prevents a still-held key from
	// restarting or emitting a stale HotRelease when later released.
	if e.Kind == KeyDown && LookupSpecial(e.Code) == SpecialEscape {
		escActive := m.hasDown || m.active || m.portalHold || m.chordOn || m.chordActive || m.sessionActive.Load() || m.picking.Load()
		if escActive {
			m.swallowed = e.Code
			m.hasSwallowed = true
			if !e.Repeat {
				if m.hasDown || m.active || m.portalHold {
					m.cancelled = true
					m.escCancelled = true
					m.active = false
					m.gen++
				}
				if m.chordOn || m.chordActive {
					m.chordCancelled = true
					m.chordActive = false
					m.gen++
				}
				emit(HotEvent{Kind: HotEscape})
			}
			return true
		}
	}

	if m.cfg.Chord != nil {
		if m.handleChordLocked(m.cfg.Chord, e, emit, replay) {
			return true
		}
	}

	switch e.Kind {
	case KeyDown:
		if LookupSpecial(e.Code) == SpecialEscape && !e.Repeat {
			emit(HotEvent{Kind: HotEscape})
		}
		if t := m.cfg.Tap; t != nil && !t.IsModifier() {
			if e.Code == t.Code && (e.Mods&ModMask) == t.Mods {
				m.swallowed = e.Code
				m.hasSwallowed = true
				if !e.Repeat {
					emit(HotEvent{Kind: HotTap})
				}
				return true
			}
		}
		if m.hasDown && !m.active {
			m.cancelPendingLocked(emit, replay)
		}
		return false

	case KeyUp:
		if m.hasSwallowed && m.swallowed == e.Code {
			m.hasSwallowed = false
			return true
		}
		return false

	case KeyModifierDown, KeyModifierUp:
		pressed := e.Kind == KeyModifierDown
		var tapCode uint32
		var hasTap bool
		if t := m.cfg.Tap; t != nil && t.IsModifier() {
			tapCode = t.Code
			hasTap = true
		}
		targetCode := e.Code
		if m.hasDown {
			targetCode = m.downCode
		}
		ours := e.Code == targetCode && (e.Code == m.cfg.Hold || (hasTap && e.Code == tapCode))
		if !ours {
			if pressed && m.hasDown && !m.active {
				m.cancelPendingLocked(emit, replay)
			}
			return false
		}

		if pressed && !m.hasDown {
			m.downCode = e.Code
			m.hasDown = true
			m.pressedAt = m.nowFn()
			m.cancelled = false
			m.escCancelled = false
			m.tapped = false
			m.gen++
			gen := m.gen
			emit(HotEvent{Kind: HotPress})
			if e.Code == m.cfg.Hold && m.cfg.Hold != 0 {
				m.scheduleFn(TapThreshold, func() {
					m.mu.Lock()
					fire := m.gen == gen && m.hasDown && !m.cancelled
					if fire {
						m.active = true
					}
					m.mu.Unlock()
					if fire {
						m.send(HotEvent{Kind: HotLongPress})
					}
				})
			}
			m.heldSwallow = m.swallowMods
			return m.heldSwallow
		}
		if pressed {
			return m.heldSwallow
		}
		if !m.hasDown {
			return false
		}

		m.hasDown = false
		m.gen++
		swallowed := m.heldSwallow
		m.heldSwallow = false
		if m.escCancelled {
			m.escCancelled = false
			m.active = false
		} else if m.active {
			m.active = false
			emit(HotEvent{Kind: HotRelease})
		} else if hasTap && e.Code == tapCode && !m.cancelled && m.nowFn().Sub(m.pressedAt) < TapThreshold {
			m.tapped = true
			emit(HotEvent{Kind: HotTap})
		} else if swallowed {
			emit(HotEvent{Kind: HotCancel})
			replay(e.Code, true)
			replay(e.Code, false)
		} else {
			emit(HotEvent{Kind: HotCancel})
		}
		return swallowed
	}
	return false
}

func (m *HotkeyMachine) cancelPendingLocked(emit func(HotEvent), replay func(uint32, bool)) {
	if m.cancelled {
		return
	}
	m.cancelled = true
	m.gen++
	emit(HotEvent{Kind: HotCancel})
	if m.heldSwallow {
		m.heldSwallow = false
		if m.hasDown {
			replay(m.downCode, true)
		}
	}
}

func (m *HotkeyMachine) handleChordLocked(
	c *Chord,
	e KeyEvent,
	emit func(HotEvent),
	replay func(uint32, bool),
) bool {
	m.trackLocked(e)

	exactKey := (!c.HasK && !m.hasHeldKey) || (c.HasK && m.hasHeldKey && m.heldKey == c.Key)
	exactMods := len(m.heldMods) == len(c.Mods)
	if exactMods {
		for _, mod := range c.Mods {
			if !slices.Contains(m.heldMods, mod) {
				exactMods = false
				break
			}
		}
	}
	exact := exactKey && exactMods

	kept := exactKey
	if kept {
		for _, mod := range c.Mods {
			if !slices.Contains(m.heldMods, mod) {
				kept = false
				break
			}
		}
	}

	if !exact && !kept {
		m.chordCancelled = false
	}
	starts := !c.HasK || (e.Kind == KeyDown && e.Code == c.Key && !e.Repeat)
	if !m.chordOn && !m.chordCancelled && exact && starts {
		if m.hasDown && !m.active {
			m.cancelPendingLocked(emit, replay)
		}
		m.chordOn = true
		m.gen++
		gen := m.gen
		emit(HotEvent{Kind: HotPress})
		m.scheduleFn(TapThreshold, func() {
			m.mu.Lock()
			fire := m.gen == gen && m.chordOn && !m.chordCancelled
			if fire {
				m.chordActive = true
			}
			m.mu.Unlock()
			if fire {
				m.send(HotEvent{Kind: HotLongPress})
			}
		})
	} else if m.chordOn {
		ok := exact
		if m.chordActive || m.chordCancelled {
			ok = kept
		}
		if !ok {
			m.chordOn = false
			m.gen++
			if m.chordCancelled {
				m.chordCancelled = false
				m.chordActive = false
			} else if m.chordActive {
				m.chordActive = false
				emit(HotEvent{Kind: HotRelease})
			} else {
				emit(HotEvent{Kind: HotCancel})
			}
		}
	}

	if m.chordOn && e.Kind == KeyDown && c.HasK && e.Code == c.Key {
		m.swallowed = e.Code
		m.hasSwallowed = true
		return true
	}
	return false
}

func (m *HotkeyMachine) trackLocked(e KeyEvent) {
	switch e.Kind {
	case KeyModifierDown, KeyModifierUp:
		if _, _, ok := LookupModifier(e.Code); !ok {
			return
		}
		m.heldMods = slices.DeleteFunc(m.heldMods, func(c uint32) bool { return c == e.Code })
		if e.Kind == KeyModifierDown {
			m.heldMods = append(m.heldMods, e.Code)
		} else if e.Mods&(ModMask|ModFn) == 0 {
			m.heldMods = nil
		}
	case KeyDown:
		m.heldMods = slices.DeleteFunc(m.heldMods, func(c uint32) bool {
			flag, _, ok := LookupModifier(c)
			return !ok || (e.Mods&flag) == 0
		})
		if !e.Repeat {
			m.heldKey = e.Code
			m.hasHeldKey = true
		}
	case KeyUp:
		if m.hasHeldKey && m.heldKey == e.Code {
			m.hasHeldKey = false
		}
	}
}

func (m *HotkeyMachine) handleRecordLocked(e KeyEvent) bool {
	done := func(sc *Shortcut) {
		m.recording.Store(false)
		m.hasRecPend = false
		m.recMulti = false
		m.send(HotEvent{Kind: HotRecorded, Recorded: sc})
	}
	switch e.Kind {
	case KeyDown:
		mods := e.Mods & ModMask
		if LookupSpecial(e.Code) == SpecialEscape && mods == 0 {
			done(nil)
		} else if mods != 0 || IsFunctionKey(e.Code) {
			done(&Shortcut{Code: e.Code, Mods: mods, Name: KeyName(e)})
		}
	case KeyModifierDown:
		if !m.hasRecPend && !m.recMulti {
			m.recPending = e.Code
			m.hasRecPend = true
		} else {
			m.hasRecPend = false
			m.recMulti = true
		}
	case KeyModifierUp:
		if m.hasRecPend && m.recPending == e.Code {
			m.hasRecPend = false
			done(&Shortcut{Code: e.Code, Mods: 0, Name: KeyName(e)})
		} else if e.Mods&(ModMask|ModFn) == 0 {
			m.hasRecPend = false
			m.recMulti = false
		}
	}
	return true
}

func (m *HotkeyMachine) handleRecordHoldLocked(e KeyEvent) bool {
	_, _, isMod := LookupModifier(e.Code)
	switch e.Kind {
	case KeyDown:
		if e.Repeat {
			return true
		}
		if LookupSpecial(e.Code) == SpecialEscape {
			m.recording.Store(false)
			m.recHeld = nil
			m.recPeak = nil
			m.send(HotEvent{Kind: HotRecordedHold, RecordedHold: nil})
			return true
		}
		if !isMod {
			m.addRecKeyLocked(e)
		}
	case KeyModifierDown:
		if isMod {
			m.addRecKeyLocked(e)
		}
	case KeyUp, KeyModifierUp:
		m.recHeld = slices.DeleteFunc(m.recHeld, func(k recKey) bool { return k.code == e.Code })
		peak := m.recPeak
		m.recPeak = nil
		slices.SortStableFunc(peak, func(a, b recKey) int {
			_, _, aMod := LookupModifier(a.code)
			_, _, bMod := LookupModifier(b.code)
			if aMod == bMod {
				return 0
			}
			if aMod {
				return -1
			}
			return 1
		})
		codes := make([]uint32, len(peak))
		names := make([]string, len(peak))
		for i, k := range peak {
			codes[i] = k.code
			names[i] = k.name
		}
		if ValidHold(codes) {
			m.recording.Store(false)
			m.recHeld = nil
			m.recPeak = nil
			m.send(HotEvent{
				Kind: HotRecordedHold,
				RecordedHold: &Combo{
					Codes: codes,
					Name:  strings.Join(names, " + "),
				},
			})
		} else {
			m.recPeak = slices.Clone(m.recHeld)
		}
	}
	return true
}

func (m *HotkeyMachine) addRecKeyLocked(e KeyEvent) {
	if slices.ContainsFunc(m.recHeld, func(k recKey) bool { return k.code == e.Code }) {
		return
	}
	k := recKey{code: e.Code, name: KeyName(e)}
	if !slices.ContainsFunc(m.recPeak, func(p recKey) bool { return p.code == e.Code }) {
		m.recPeak = append(m.recPeak, k)
	}
	m.recHeld = append(m.recHeld, k)
}
