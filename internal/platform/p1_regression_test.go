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

func TestP1ClipboardLeaseLockedConsecutivePastesAndPrePostUnlockCopyInterleaves(t *testing.T) {
	var lease ClipboardLease[string]
	curClip := "USER_ORIGINAL"
	var curSeq uint64 = 10

	writeClip := func(val string) uint64 {
		curClip = val
		curSeq++
		return curSeq
	}

	// 1. Consecutive Paste("P1") then Paste("P2") within 500ms must restore "USER_ORIGINAL", NEVER "P1"!
	gen1, tok1, err := lease.ExecutePasteLocked(
		func(shouldSnapshot func(uint64) bool) (string, uint64, error) {
			var snap string
			if shouldSnapshot(curSeq) {
				snap = curClip
			}
			return snap, writeClip("TEMP_P1"), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	gen2, tok2, err := lease.ExecutePasteLocked(
		func(shouldSnapshot func(uint64) bool) (string, uint64, error) {
			if shouldSnapshot(curSeq) {
				t.Fatal("second paste within active lease window should reuse original snapshot, not snapshot TEMP_P1")
			}
			return "", writeClip("TEMP_P2"), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// P1's 500ms timer fires first -> ignored because gen2 superseded gen1.
	_ = lease.CompleteRestore(gen1, tok1, func(expected uint64, orig string) error {
		t.Fatal("superseded timer gen1 must not run restore callback")
		return nil
	})
	if curClip != "TEMP_P2" {
		t.Fatalf("expected TEMP_P2 still active before gen2 timer, got %q", curClip)
	}

	// 2. INTERLEAVE A (Pre-OS-Lock Copy during active lease):
	// Before gen2's 500ms timer fires, user hits Ctrl+C ("USER_COPIED_MID_LEASE") right BEFORE
	// Paste("P3") opens the OS clipboard lock! Inside withOSLock, shouldSnapshot(curSeq) sees
	// curSeq != tok2 and MUST take a fresh snapshot of "USER_COPIED_MID_LEASE"!
	writeClip("USER_COPIED_MID_LEASE")
	gen3, tok3, err := lease.ExecutePasteLocked(
		func(shouldSnapshot func(uint64) bool) (string, uint64, error) {
			if !shouldSnapshot(curSeq) {
				t.Fatal("expected shouldSnapshot=true when external copy occurred right before OS clipboard lock")
			}
			snap := curClip
			ownedPostWriteSeq := writeClip("TEMP_P3")
			return snap, ownedPostWriteSeq, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	// Superseded gen2 timer does nothing.
	_ = lease.CompleteRestore(gen2, tok2, func(uint64, string) error {
		t.Fatal("superseded timer gen2 must not run")
		return nil
	})
	// When gen3's 500ms timer completes with no further user copy, it restores "USER_COPIED_MID_LEASE"!
	_ = lease.CompleteRestore(gen3, tok3, func(expected uint64, orig string) error {
		if curSeq == expected {
			writeClip(orig)
		}
		return nil
	})
	if curClip != "USER_COPIED_MID_LEASE" {
		t.Fatalf("expected pre-lock external copy USER_COPIED_MID_LEASE preserved & restored, got %q", curClip)
	}

	// 3. INTERLEAVE B (Immediate Post-OS-Unlock Copy):
	// Paste("P4") captures ownedPostWriteSeq INSIDE the OS clipboard lock, then closes the lock.
	// One microsecond AFTER CloseClipboard(), an external app copies "USER_POST_UNLOCK_COPY"
	// (incrementing curSeq). CompleteRestore MUST NOT misclaim the post-unlock sequence as ours!
	gen4, tok4, err := lease.ExecutePasteLocked(
		func(shouldSnapshot func(uint64) bool) (string, uint64, error) {
			var snap string
			if shouldSnapshot(curSeq) {
				snap = curClip
			}
			// Captured strictly BEFORE CloseClipboard():
			ownedSeq := writeClip("TEMP_P4")
			// Simulate external copy racing immediately after CloseClipboard() before ExecutePasteLocked returns:
			writeClip("USER_POST_UNLOCK_COPY")
			return snap, ownedSeq, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = lease.CompleteRestore(gen4, tok4, func(expected uint64, orig string) error {
		if curSeq == expected {
			writeClip(orig)
		}
		return nil
	})
	if curClip != "USER_POST_UNLOCK_COPY" {
		t.Fatalf("expected post-unlock external copy USER_POST_UNLOCK_COPY never clobbered, got %q", curClip)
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

func TestP1TyperVerifiesIntraWindowControlCaretAndWin32EmptyEdit(t *testing.T) {
	// Verify Win32 empty Edit/RichEdit control at offset (0, 0) with EM_GETSEL msgRes=0 reports HasCaret=true,
	// whereas Chrome/Electron canvas returning 0 from DefWindowProcW reports HasCaret=false.
	cs, ce, has := EvalWin32EditSelection(true, "Edit", 0, 0, 0)
	if !has || cs != 0 || ce != 0 {
		t.Fatalf("expected empty Win32 Edit control (0,0,msgRes=0) to report HasCaret=true, got (%d,%d,%v)", cs, ce, has)
	}
	if _, _, hasRich := EvalWin32EditSelection(true, "RichEditD2DPT", 0, 0, 0); !hasRich {
		t.Fatal("expected Win11 Notepad RichEditD2DPT at offset 0 to report HasCaret=true")
	}
	if _, _, hasChrome := EvalWin32EditSelection(true, "Chrome_RenderWidgetHostHWND", 0, 0, 0); hasChrome {
		t.Fatal("expected Chrome_RenderWidgetHostHWND (0,0,msgRes=0) to report HasCaret=false")
	}

	// Start streaming into an empty Win32 Edit control at CaretStart=0!
	cs0, ce0, ok0 := EvalWin32EditSelection(true, "Edit", 0, 0, 0)
	bk := &focusSwitchingBackend{
		front: FrontApp{
			Name:        "Notepad",
			PID:         42,
			Handle:      0x100,
			FocusHandle: 0xA1,
			CaretStart:  cs0,
			CaretEnd:    ce0,
			HasCaret:    ok0,
		},
	}
	typer := NewTyperForTarget(bk, bk.front)

	// 1. Append "hello" advances caret 0 -> 5; subsequent in-place diff "hellX" (bs=1) succeeds!
	if err := typer.Update("hello"); err != nil {
		t.Fatal(err)
	}
	if err := typer.Update("hellX"); err != nil {
		t.Fatalf("expected backspace rewrite from empty Win32 Edit control (0->5) to succeed, got %v", err)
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

	// 3. Same window & same control, but user manually moved cursor (CaretStart 5 -> 2):
	bk2 := &focusSwitchingBackend{
		front: FrontApp{
			Name:        "Notepad",
			PID:         42,
			Handle:      0x100,
			FocusHandle: 0xA1,
			CaretStart:  0,
			CaretEnd:    0,
			HasCaret:    true,
		},
	}
	typer2 := NewTyperForTarget(bk2, bk2.front)
	if err := typer2.Update("hello"); err != nil {
		t.Fatal(err)
	}
	bk2.front.CaretStart = 2
	bk2.front.CaretEnd = 2
	if err := typer2.Update("heZ"); !errors.Is(err, ErrTargetFocusChanged) {
		t.Fatalf("expected manual cursor move within same field to block backspace, got %v", err)
	}
	if bk2.backsp != 0 || typer2.Pending() != "heZ" {
		t.Fatalf("expected 0 backspaces after cursor move, got backsp=%d pending=%q", bk2.backsp, typer2.Pending())
	}
}

func TestP1VerifyInjectedInputCountCatchesUIPIZeroAndPartialSendInput(t *testing.T) {
	if err := VerifyInjectedInputCount(4, 4, nil); err != nil {
		t.Fatalf("expected full injection 4/4 to pass, got %v", err)
	}
	if err := VerifyInjectedInputCount(4, 0, errors.New("Access is denied.")); err == nil {
		t.Fatal("expected UIPI-blocked SendInput (0/4) to return non-nil error")
	}
	if err := VerifyInjectedInputCount(4, 2, nil); err == nil {
		t.Fatal("expected partial SendInput (2/4) to return non-nil error")
	}
}


type atomicChromeBackend struct {
	focusSwitchingBackend
	replaceCalls int
}

func (b *atomicChromeBackend) ReplaceText(bs int, suffix string) error {
	b.replaceCalls++
	b.backsp += bs
	runes := []rune(b.typed)
	if bs <= len(runes) {
		b.typed = string(runes[:len(runes)-bs]) + suffix
	}
	return nil
}

func TestV107ModernAppStreamDiffWithoutEMGetSelAndUserNavigationGuard(t *testing.T) {
	// Simulate Chrome / VS Code / WeChat (HasCaret = false, valid Handle & FocusHandle)
	bk := &atomicChromeBackend{
		focusSwitchingBackend: focusSwitchingBackend{
			front: FrontApp{
				Name:        "Chrome",
				PID:         888,
				Handle:      0x2000,
				FocusHandle: 0xC100,
				HasCaret:    false,
			},
		},
	}
	typer := NewTyperForTarget(bk, bk.front)

	if err := typer.Update("今天天气真不错"); err != nil {
		t.Fatalf("initial stream append failed: %v", err)
	}
	// Dynamic ASR punctuation/word revision (bs = 2) MUST succeed on Chrome without false FocusChangedWarning!
	if err := typer.Update("今天天气非常好！"); err != nil {
		t.Fatalf("expected live stream-diff rewrite on Chrome (HasCaret=false) to succeed, got %v", err)
	}
	if bk.replaceCalls != 1 || bk.typed != "今天天气非常好！" {
		t.Fatalf("expected atomic ReplaceText -> '今天天气非常好！', got calls=%d typed=%q", bk.replaceCalls, bk.typed)
	}

	// Simulate user pressing physical Arrow/Tab key during streaming -> MarkUserNavigated halts destructive backspace!
	typer.MarkUserNavigated()
	if err := typer.Update("今天天气一般"); !errors.Is(err, ErrTargetFocusChanged) {
		t.Fatalf("expected ErrTargetFocusChanged after user physical navigation key, got %v", err)
	}
	if !typer.Degraded() || typer.Pending() != "今天天气一般" {
		t.Fatalf("expected degraded pending='今天天气一般', got degraded=%v pending=%q", typer.Degraded(), typer.Pending())
	}
}

func TestV107WinLLNormalizeExtendedModifiersAndAltGrSyntheticCtrlImmunity(t *testing.T) {
	if vk, ign := NormalizeWinLLKey(0x11, 0x1D, 0x01); ign || vk != 0xA3 {
		t.Fatalf("expected extended VK_CONTROL -> 0xA3 (Right Ctrl), got 0x%X ign=%v", vk, ign)
	}
	if vk, ign := NormalizeWinLLKey(0x12, 0x38, 0x01); ign || vk != 0xA5 {
		t.Fatalf("expected extended VK_MENU -> 0xA5 (Right Alt), got 0x%X ign=%v", vk, ign)
	}
	if vk, ign := NormalizeWinLLKey(0x10, 0x36, 0x00); ign || vk != 0xA1 {
		t.Fatalf("expected scanCode 0x36 VK_SHIFT -> 0xA1 (Right Shift), got 0x%X ign=%v", vk, ign)
	}
	if _, ign := NormalizeWinLLKey(0xA2, 0x21D, 0x00); !ign {
		t.Fatal("expected synthetic AltGr Left Ctrl (scanCode 0x21D) to be ignored")
	}
	if vk, ign := NormalizeWinLLKey(0x11, 0xE01D, 0x00); ign || vk != 0xA3 {
		t.Fatalf("expected remote 0xE01D VK_CONTROL without LLKHF_EXTENDED -> 0xA3, got 0x%X ign=%v", vk, ign)
	}
	if vk, ign := NormalizeWinLLKey(0x12, 0xE038, 0x00); ign || vk != 0xA5 {
		t.Fatalf("expected remote 0xE038 VK_MENU without LLKHF_EXTENDED -> 0xA5, got 0x%X ign=%v", vk, ign)
	}

	// Releasing an unrelated modifier (KeyModifierUp) while Hold key is pressed must NOT cancel pending LongPress!
	var events []HotEvent
	var timers []func()
	now := time.Unix(9000, 0)
	hm := NewHotkeyMachine(true, nil, func(ev HotEvent) { events = append(events, ev) })
	hm.SetClockAndScheduler(func() time.Time { return now }, func(_ time.Duration, fn func()) { timers = append(timers, fn) })

	hold := hm.Config().Hold
	var otherMod uint32
	for _, hk := range AvailableHoldKeys() {
		if hk.Code != hold {
			if _, _, ok := LookupModifier(hk.Code); ok {
				otherMod = hk.Code
				break
			}
		}
	}
	if otherMod != 0 {
		hm.Handle(KeyEvent{Kind: KeyModifierDown, Code: hold})
		// Unrelated modifier UP arrives before 300ms:
		hm.Handle(KeyEvent{Kind: KeyModifierUp, Code: otherMod})
		now = now.Add(350 * time.Millisecond)
		timers[0]()
		hm.Handle(KeyEvent{Kind: KeyModifierUp, Code: hold})
		if len(events) != 3 || events[1].Kind != HotLongPress || events[2].Kind != HotRelease {
			t.Fatalf("expected unrelated KeyModifierUp NOT to cancel Hold key, got %+v", events)
		}
	}
}


func TestV107ResolveHoldKeyCodeAliasesAndDefaultTapNoCollision(t *testing.T) {
	def := DefaultHotkeyConfig()
	if def.Hold == 0 || def.Tap == nil || def.Tap.Code == 0 {
		t.Fatalf("expected valid default Hold & Tap, got %+v", def)
	}
	if def.Hold == def.Tap.Code {
		t.Fatalf("default Hold (0x%X) MUST NOT collide with default Tap (0x%X)", def.Hold, def.Tap.Code)
	}
	for _, hk := range AvailableHoldKeys() {
		got, ok := ResolveHoldKeyCode(hk.ID)
		if !ok || got != hk.Code {
			t.Fatalf("ResolveHoldKeyCode(%q) = (0x%X, %v), want 0x%X", hk.ID, got, ok, hk.Code)
		}
	}
	rctrl1, _ := ResolveHoldKeyCode("rctrl")
	rctrl2, _ := ResolveHoldKeyCode("rightCtrl")
	ralt1, _ := ResolveHoldKeyCode("ralt")
	ralt2, _ := ResolveHoldKeyCode("rightAlt")
	if rctrl1 != rctrl2 || ralt1 != ralt2 || rctrl1 == ralt1 {
		t.Fatalf("alias mismatch: rctrl=(0x%X,0x%X) ralt=(0x%X,0x%X)", rctrl1, rctrl2, ralt1, ralt2)
	}
}
