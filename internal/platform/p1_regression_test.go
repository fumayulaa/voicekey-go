package platform

import (
	"errors"
	"testing"
	"time"
)

func TestP1HotkeyMachinePreloadsDefaultRightAltConfig(t *testing.T) {
	var events []HotEvent
	var timers []func()
	now := time.Unix(5000, 0)

	// Do NOT call SetConfig manually: default rightAlt must already be active.
	hm := NewHotkeyMachine(false, nil, func(ev HotEvent) {
		events = append(events, ev)
	})
	hm.SetClockAndScheduler(func() time.Time { return now }, func(_ time.Duration, fn func()) {
		timers = append(timers, fn)
	})

	cfg := hm.Config()
	if cfg.Hold == 0 {
		t.Fatal("expected NewHotkeyMachine to preload non-zero default Hold keycode")
	}
	flag, _, ok := LookupModifier(cfg.Hold)
	if !ok {
		t.Fatalf("default Hold keycode %d is not a valid modifier on this OS", cfg.Hold)
	}

	hm.Handle(KeyEvent{Kind: KeyModifierDown, Code: cfg.Hold, Mods: flag})
	if len(timers) != 1 {
		t.Fatalf("expected 1 timer scheduled for default rightAlt hold, got %d", len(timers))
	}
	now = now.Add(350 * time.Millisecond)
	timers[0]()
	hm.Handle(KeyEvent{Kind: KeyModifierUp, Code: cfg.Hold, Mods: 0})

	if len(events) != 3 || events[0].Kind != HotPress || events[1].Kind != HotLongPress || events[2].Kind != HotRelease {
		t.Fatalf("expected Press+LongPress+Release with default config, got %+v", events)
	}

	// Verify ResolveHotkeyConfig translates legacy camelCase "rightAlt" and foreign 0xA3 tap code.
	resolved := ResolveHotkeyConfig("rightAlt", nil, &Shortcut{Code: 0xA3, Mods: 0, Name: "右 Ctrl"})
	if resolved.Hold == 0 || resolved.Tap == nil || resolved.Tap.Code == 0 {
		t.Fatalf("unexpected resolved config: %+v", resolved)
	}
	if _, _, ok := LookupModifier(resolved.Tap.Code); !ok {
		t.Fatalf("resolved Tap code %d is not a valid modifier on this OS", resolved.Tap.Code)
	}
}

type focusSwitchingBackend struct {
	Backend
	front  FrontApp
	typed  string
	backsp int
}

func (b *focusSwitchingBackend) FrontApplication() FrontApp { return b.front }
func (b *focusSwitchingBackend) Backspace(n int) error {
	b.backsp += n
	return nil
}
func (b *focusSwitchingBackend) TypeText(s string) error {
	b.typed += s
	return nil
}

func TestP1TyperBlocksDestructiveBackspaceWhenFocusChangesOrUnknown(t *testing.T) {
	bk := &focusSwitchingBackend{
		front: FrontApp{Name: "Notes", PID: 42, Handle: 0x100},
	}
	typer := NewTyperForTarget(bk, bk.front)
	if err := typer.Update("hello world"); err != nil {
		t.Fatal(err)
	}
	if bk.typed != "hello world" || bk.backsp != 0 {
		t.Fatalf("unexpected initial state: typed=%q backsp=%d", bk.typed, bk.backsp)
	}

	// Switch foreground window: shrinking update must NOT emit backspaces.
	bk.front = FrontApp{Name: "Terminal", PID: 99, Handle: 0x200}
	err := typer.Update("hello go")
	if !errors.Is(err, ErrTargetFocusChanged) {
		t.Fatalf("expected ErrTargetFocusChanged, got %v", err)
	}
	if bk.backsp != 0 || !typer.Degraded() || typer.Pending() != "hello go" {
		t.Fatalf("expected 0 backspaces and degraded=true, got backsp=%d degraded=%v pending=%q",
			bk.backsp, typer.Degraded(), typer.Pending())
	}

	// Also test unknown window identity (e.g. generic Wayland): pure appends work, destructive backspaces halt.
	bkUnknown := &focusSwitchingBackend{}
	typerUnknown := NewTyperForTarget(bkUnknown, FrontApp{})
	if err := typerUnknown.Update("abc"); err != nil {
		t.Fatalf("expected forward append to succeed when focus identity unavailable, got %v", err)
	}
	if err := typerUnknown.Update("abX"); !errors.Is(err, ErrTargetFocusChanged) {
		t.Fatalf("expected destructive backspace to halt when focus identity cannot be verified, got %v", err)
	}
	if bkUnknown.backsp != 0 {
		t.Fatalf("expected 0 backspaces on unverifiable target, got %d", bkUnknown.backsp)
	}
}
