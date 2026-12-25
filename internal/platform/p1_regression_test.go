package platform

import (
	"errors"
	"testing"
	"time"
	"unicode/utf8"
)

func TestP1HotkeyMachinePreloadsDefaultAndHandlesWaylandPortalLogicalEvents(t *testing.T) {
	var events []HotEvent
	var timers []func()
	now := time.Unix(5000, 0)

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
	now = now.Add(350 * time.Millisecond)
	timers[0]()
	hm.Handle(KeyEvent{Kind: KeyModifierUp, Code: cfg.Hold, Mods: 0})
	if len(events) != 3 || events[0].Kind != HotPress || events[1].Kind != HotLongPress || events[2].Kind != HotRelease {
		t.Fatalf("expected Press+LongPress+Release with default config, got %+v", events)
	}

	// Switch user config to LeftAlt (or custom chord) and verify Wayland Portal logical
	// shortcut signals STILL trigger Hold and Tap without physical keycode mismatch!
	lalt, _ := ResolveHoldKeyCode("lalt")
	hm.SetConfig(HotkeyConfig{Hold: lalt})
	events = nil
	timers = nil

	hm.Handle(KeyEvent{Kind: KeyPortalHoldDown})
	if len(timers) != 1 {
		t.Fatalf("expected 1 timer for KeyPortalHoldDown, got %d", len(timers))
	}
	now = now.Add(350 * time.Millisecond)
	timers[0]()
	hm.Handle(KeyEvent{Kind: KeyPortalHoldUp})
	hm.Handle(KeyEvent{Kind: KeyPortalTap})

	if len(events) != 4 ||
		events[0].Kind != HotPress ||
		events[1].Kind != HotLongPress ||
		events[2].Kind != HotRelease ||
		events[3].Kind != HotTap {
		t.Fatalf("expected Wayland portal logical events to fire regardless of LeftAlt config, got %+v", events)
	}
}

func TestP1ClipboardLeaseConsecutivePastesAndUserCopyInterleave(t *testing.T) {
	var lease ClipboardLease[string]
	curClip := "USER_ORIGINAL"
	var curSeq uint64 = 10

	writeClip := func(val string) uint64 {
		curClip = val
		curSeq++
		return curSeq
	}

	// 1. Consecutive Paste("P1") then Paste("P2") within 500ms must restore "USER_ORIGINAL", NEVER "P1"!
	gen1, tok1, err := lease.ExecutePaste(
		func() uint64 { return curSeq },
		func(needSnapshot bool) (string, uint64, error) {
			var snap string
			if needSnapshot {
				snap = curClip
			}
			return snap, writeClip("TEMP_P1"), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	gen2, tok2, err := lease.ExecutePaste(
		func() uint64 { return curSeq },
		func(needSnapshot bool) (string, uint64, error) {
			if needSnapshot {
				t.Fatal("second paste within active lease window should reuse original snapshot, not snapshot TEMP_P1")
			}
			return "", writeClip("TEMP_P2"), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// P1's 500ms timer fires first -> must be ignored because gen2 superseded gen1.
	_ = lease.CompleteRestore(gen1, tok1, func(expected uint64, orig string) error {
		t.Fatal("superseded timer gen1 must not run restore callback")
		return nil
	})
	if curClip != "TEMP_P2" {
		t.Fatalf("expected TEMP_P2 still active before gen2 timer, got %q", curClip)
	}

	// P2's 500ms timer fires -> restores USER_ORIGINAL!
	_ = lease.CompleteRestore(gen2, tok2, func(expected uint64, orig string) error {
		if curSeq == expected {
			writeClip(orig)
		}
		return nil
	})
	if curClip != "USER_ORIGINAL" {
		t.Fatalf("expected USER_ORIGINAL restored after consecutive pastes, got %q", curClip)
	}

	// 2. Interleaved user Ctrl+C copy before restore timer must NOT be overwritten!
	gen3, tok3, err := lease.ExecutePaste(
		func() uint64 { return curSeq },
		func(needSnapshot bool) (string, uint64, error) {
			return curClip, writeClip("TEMP_P3"), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	// User copies fresh content before 500ms restore timer fires:
	writeClip("USER_NEW_COPY")

	_ = lease.CompleteRestore(gen3, tok3, func(expected uint64, orig string) error {
		// Re-check inside OS clipboard lock: curSeq != expected -> do NOT overwrite!
		if curSeq == expected {
			writeClip(orig)
		}
		return nil
	})
	if curClip != "USER_NEW_COPY" {
		t.Fatalf("expected interleaved USER_NEW_COPY preserved, got %q", curClip)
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
	if b.front.HasCaret {
		b.front.CaretStart -= n
		b.front.CaretEnd = b.front.CaretStart
	}
	return nil
}
func (b *focusSwitchingBackend) TypeText(s string) error {
	b.typed += s
	if b.front.HasCaret {
		n := utf8.RuneCountInString(s)
		b.front.CaretStart += n
		b.front.CaretEnd = b.front.CaretStart
	}
	return nil
}

func TestP1TyperVerifiesIntraWindowControlAndCaretOffsetBeforeBackspace(t *testing.T) {
	bk := &focusSwitchingBackend{
		front: FrontApp{
			Name:        "Editor",
			PID:         42,
			Handle:      0x100,
			FocusHandle: 0xA1,
			CaretStart:  10,
			CaretEnd:    10,
			HasCaret:    true,
		},
	}
	typer := NewTyperForTarget(bk, bk.front)

	// 1. Append "hello" advances caret 10 -> 15; subsequent in-place diff "hellX" (bs=1) succeeds!
	if err := typer.Update("hello"); err != nil {
		t.Fatal(err)
	}
	if err := typer.Update("hellX"); err != nil {
		t.Fatalf("expected backspace rewrite at verified same control & caret=15 to succeed, got %v", err)
	}
	if bk.backsp != 1 || typer.Typed() != "hellX" {
		t.Fatalf("unexpected state after verified rewrite: backsp=%d typed=%q", bk.backsp, typer.Typed())
	}

	// 2. User clicks a DIFFERENT input field inside the SAME window (same HWND 0x100, FocusHandle 0xA1 -> 0xA2):
	bk.front.FocusHandle = 0xA2
	if err := typer.Update("heZ"); !errors.Is(err, ErrTargetFocusChanged) {
		t.Fatalf("expected intra-window control switch to block backspace, got %v", err)
	}
	if bk.backsp != 1 || !typer.Degraded() || typer.Pending() != "heZ" {
		t.Fatalf("expected no extra backspaces on control switch, got backsp=%d degraded=%v pending=%q",
			bk.backsp, typer.Degraded(), typer.Pending())
	}

	// 3. Same window & same control, but user manually moved cursor (CaretStart 15 -> 4):
	bk2 := &focusSwitchingBackend{
		front: FrontApp{
			Name:        "Editor",
			PID:         42,
			Handle:      0x100,
			FocusHandle: 0xA1,
			CaretStart:  10,
			CaretEnd:    10,
			HasCaret:    true,
		},
	}
	typer2 := NewTyperForTarget(bk2, bk2.front)
	if err := typer2.Update("hello"); err != nil {
		t.Fatal(err)
	}
	bk2.front.CaretStart = 4
	bk2.front.CaretEnd = 4
	if err := typer2.Update("heZ"); !errors.Is(err, ErrTargetFocusChanged) {
		t.Fatalf("expected manual cursor move within same field to block backspace, got %v", err)
	}
	if bk2.backsp != 0 || typer2.Pending() != "heZ" {
		t.Fatalf("expected 0 backspaces after cursor move, got backsp=%d pending=%q", bk2.backsp, typer2.Pending())
	}
}
