package platform

import (
	"testing"
	"time"
)

func testEscCode() uint32 {
	for _, c := range []uint32{0x1B, 53, 0xFF1B, 1} {
		if LookupSpecial(c) == SpecialEscape {
			return c
		}
	}
	return 0
}

func TestHotkeyMachineEscForceCancelWhileHolding(t *testing.T) {
	mod := testModCode()
	esc := testEscCode()
	if mod == 0 || esc == 0 {
		t.Skip("no modifier or escape key defined on this platform")
	}
	flag, _, _ := LookupModifier(mod)

	var events []HotEvent
	var replays int
	var timers []func()
	now := time.Unix(2000, 0)

	hm := NewHotkeyMachine(true, func(_ uint32, _ bool) {
		replays++
	}, func(ev HotEvent) {
		events = append(events, ev)
	})
	hm.SetClockAndScheduler(func() time.Time { return now }, func(_ time.Duration, fn func()) {
		timers = append(timers, fn)
	})
	hm.SetConfig(HotkeyConfig{Hold: mod})

	// 1. Hold key past TapThreshold -> HotPress + HotLongPress
	hm.Handle(KeyEvent{Kind: KeyModifierDown, Code: mod, Mods: flag})
	now = now.Add(400 * time.Millisecond)
	if len(timers) == 0 {
		t.Fatal("expected hold timer scheduled")
	}
	timers[len(timers)-1]()
	if len(events) != 2 || events[1].Kind != HotLongPress {
		t.Fatalf("expected [HotPress, HotLongPress], got %+v", events)
	}

	// 2. Press Esc while STILL holding modifier -> must swallow Esc KeyDown & KeyUp and emit HotEscape
	if !hm.Handle(KeyEvent{Kind: KeyDown, Code: esc, Mods: flag}) {
		t.Fatal("expected Esc KeyDown to be swallowed during active hold")
	}
	if !hm.Handle(KeyEvent{Kind: KeyUp, Code: esc, Mods: flag}) {
		t.Fatal("expected Esc KeyUp to be swallowed after swallowed KeyDown")
	}
	if len(events) != 3 || events[2].Kind != HotEscape {
		t.Fatalf("expected HotEscape, got %+v", events)
	}

	// 3. Key repeat on still-held modifier must NOT restart a session
	hm.Handle(KeyEvent{Kind: KeyModifierDown, Code: mod, Mods: flag})
	if len(events) != 3 {
		t.Fatalf("expected no new events while modifier still held after Esc, got %+v", events)
	}

	// 4. Releasing the modifier later must NOT emit HotRelease or replay modifier tap
	hm.Handle(KeyEvent{Kind: KeyModifierUp, Code: mod, Mods: 0})
	if len(events) != 3 {
		t.Fatalf("expected no stale HotRelease/HotCancel after Esc force-cancel, got %+v", events)
	}
	if replays != 0 {
		t.Fatalf("expected 0 modifier replays after Esc force-cancel, got %d", replays)
	}
}

func TestHotkeyMachineEscSwallowedDuringSessionActiveAndPassThroughWhenIdle(t *testing.T) {
	esc := testEscCode()
	if esc == 0 {
		t.Skip("no escape key defined on this platform")
	}

	var events []HotEvent
	hm := NewHotkeyMachine(false, nil, func(ev HotEvent) {
		events = append(events, ev)
	})

	// Idle: Esc is NOT swallowed so foreground apps still receive Esc normally.
	if hm.Handle(KeyEvent{Kind: KeyDown, Code: esc}) {
		t.Fatal("expected Esc NOT swallowed when idle")
	}

	// Active Tap-to-Talk / processing session: Esc MUST be swallowed and emit HotEscape.
	hm.SetSessionActive(true)
	if !hm.Handle(KeyEvent{Kind: KeyDown, Code: esc}) {
		t.Fatal("expected Esc KeyDown swallowed when sessionActive=true")
	}
	if !hm.Handle(KeyEvent{Kind: KeyUp, Code: esc}) {
		t.Fatal("expected Esc KeyUp swallowed when sessionActive=true")
	}
	if len(events) == 0 || events[len(events)-1].Kind != HotEscape {
		t.Fatalf("expected HotEscape emitted, got %+v", events)
	}
}
