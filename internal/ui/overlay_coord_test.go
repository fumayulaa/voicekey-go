package ui

import (
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/platform"
)

type fakeOverlayWindow struct {
	visible     bool
	ignoreMouse bool
	shows       int
	hides       int
	ignoreSets  int
}

func (w *fakeOverlayWindow) applyHud(oc *OverlayCoordinator, seq uint64, st *HudState) bool {
	act, ok := oc.ResolveHudWindow(seq, w.visible)
	if !ok {
		return false
	}
	if st != nil {
		st.Apply(act.Snap)
	}
	if act.UpdateIgnoreMouse {
		w.ignoreMouse = act.IgnoreMouse
		w.ignoreSets++
	}
	if act.Show {
		w.visible = true
		w.shows++
	} else if act.Hide {
		w.visible = false
		w.hides++
	}
	return true
}

func (w *fakeOverlayWindow) applyPick(oc *OverlayCoordinator, seq uint64) (PickWindowAction, bool) {
	act, ok := oc.ResolvePickWindow(seq, w.visible)
	if !ok {
		return act, false
	}
	if act.Show {
		w.visible = true
		w.shows++
	} else if act.Hide {
		w.visible = false
		w.hides++
	}
	return act, true
}

func (w *fakeOverlayWindow) applyFloat(oc *OverlayCoordinator, seq uint64) bool {
	act, ok := oc.ResolveFloatWindow(seq, w.visible)
	if !ok {
		return false
	}
	if act.Show {
		w.visible = true
		w.shows++
	} else if act.Hide {
		w.visible = false
		w.hides++
	}
	return true
}

func TestOverlayCoordinatorMutualExclusion(t *testing.T) {
	oc := NewOverlayCoordinator(true)
	hudWin := &fakeOverlayWindow{ignoreMouse: true}
	pickWin := &fakeOverlayWindow{}
	floatWin := &fakeOverlayWindow{}
	hudState := NewHudState()

	syncFloat := func(alwaysShow bool) {
		seq := oc.RequestFloatSync(alwaysShow)
		floatWin.applyFloat(oc, seq)
	}

	// Initially idle with AlwaysShowFloat=true -> FloatPill visible, HUD & Pick hidden.
	syncFloat(true)
	if !floatWin.visible || floatWin.shows != 1 {
		t.Fatalf("expected FloatPill shown once on idle, visible=%v shows=%d", floatWin.visible, floatWin.shows)
	}

	cases := []struct {
		name string
		step func()
	}{
		{
			name: "recording",
			step: func() {
				p := oc.OnHud(controller.HudSnapshot{Seq: 1, Mode: controller.ModeSingle, Recording: true, Level: 0.6})
				if !p.Accepted || !p.Show || !p.VisChanged {
					t.Fatalf("unexpected recording plan: %+v", p)
				}
				syncFloat(true)
				hudWin.applyHud(oc, p.Seq, hudState)
			},
		},
		{
			name: "stopping_processing",
			step: func() {
				p := oc.OnHud(controller.HudSnapshot{Seq: 2, Mode: controller.ModeSingle, Processing: true, Text: "开会"})
				if !p.Accepted || !p.Show || p.VisChanged {
					t.Fatalf("unexpected processing plan: %+v", p)
				}
				syncFloat(true)
				hudWin.applyHud(oc, p.Seq, hudState)
			},
		},
		{
			name: "pending_confirm",
			step: func() {
				p := oc.OnHud(controller.HudSnapshot{Seq: 3, Mode: controller.ModeIdle, PendingConfirm: true, Text: "待确认文本", Err: controller.FocusChangedWarning})
				if !p.Accepted || !p.Show || !p.Picking || !p.SessionActive {
					t.Fatalf("unexpected pending confirm plan: %+v", p)
				}
				syncFloat(true)
				hudWin.applyHud(oc, p.Seq, hudState)
			},
		},
		{
			name: "error_toast",
			step: func() {
				p := oc.OnHud(controller.HudSnapshot{Seq: 4, Mode: controller.ModeIdle, Err: "识别超时"})
				if !p.Accepted || !p.Show {
					t.Fatalf("unexpected error toast plan: %+v", p)
				}
				syncFloat(true)
				hudWin.applyHud(oc, p.Seq, hudState)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.step()
			if !hudWin.visible {
				t.Fatalf("%s: expected HUD visible", tc.name)
			}
			if floatWin.visible {
				t.Fatalf("%s: FloatPill must be hidden while HUD is visible", tc.name)
			}
			if oc.FloatShouldShow() {
				t.Fatalf("%s: FloatShouldShow() must be false", tc.name)
			}
		})
	}

	// Clear error toast -> HUD hides, FloatPill reappears.
	idlePlan := oc.OnHud(controller.HudSnapshot{Seq: 5, Mode: controller.ModeIdle})
	if !idlePlan.VisChanged || idlePlan.Show {
		t.Fatalf("expected HUD visibility transition to false, got %+v", idlePlan)
	}
	hudWin.applyHud(oc, idlePlan.Seq, hudState)
	syncFloat(true)
	if hudWin.visible || !floatWin.visible {
		t.Fatalf("expected HUD hidden and FloatPill restored on idle, hud=%v float=%v", hudWin.visible, floatWin.visible)
	}

	// Pick mode with candidate rows -> Pick visible, FloatPill hidden.
	pickPlan := oc.OnPick(controller.PickSnapshot{
		Seq:  1,
		Mode: controller.ModePick,
		Rows: []controller.CandidateRow{{ProviderID: "a", Text: "结果A", State: controller.RowFinal}},
	})
	if !pickPlan.Accepted || !pickPlan.Show || !pickPlan.VisChanged || !pickPlan.Picking || !pickPlan.SessionActive {
		t.Fatalf("unexpected pick plan: %+v", pickPlan)
	}
	syncFloat(true)
	pickWin.applyPick(oc, pickPlan.Seq)
	if !pickWin.visible || floatWin.visible {
		t.Fatalf("expected Pick visible and FloatPill hidden, pick=%v float=%v", pickWin.visible, floatWin.visible)
	}

	// Pick mode closes -> Pick hidden, FloatPill restored.
	pickIdle := oc.OnPick(controller.PickSnapshot{Seq: 2, Mode: controller.ModeIdle})
	pickWin.applyPick(oc, pickIdle.Seq)
	syncFloat(true)
	if pickWin.visible || !floatWin.visible {
		t.Fatalf("expected Pick hidden and FloatPill restored, pick=%v float=%v", pickWin.visible, floatWin.visible)
	}

	// Disabling AlwaysShowFloat hides FloatPill even when idle.
	syncFloat(false)
	if floatWin.visible {
		t.Fatal("expected FloatPill hidden when AlwaysShowFloat=false")
	}
}

func TestOverlayCoordinatorTransitionOnlyShowHideAndFrameUpdates(t *testing.T) {
	oc := NewOverlayCoordinator(true)
	hudWin := &fakeOverlayWindow{ignoreMouse: true}
	hudState := NewHudState()

	// 50 live 20ms frames must call ShowInactive() ONLY ONCE while still updating level/text signals!
	for i := 1; i <= 50; i++ {
		lvl := float32(i) / 50.0
		p := oc.OnHud(controller.HudSnapshot{
			Seq:       uint64(i),
			Mode:      controller.ModeSingle,
			Recording: true,
			Level:     lvl,
			Text:      "实时字幕",
		})
		if !hudWin.applyHud(oc, p.Seq, hudState) {
			t.Fatalf("frame %d unexpectedly rejected", i)
		}
	}
	if hudWin.shows != 1 || hudWin.hides != 0 {
		t.Fatalf("expected exactly 1 ShowInactive and 0 Hide across 50 visible frames, got shows=%d hides=%d",
			hudWin.shows, hudWin.hides)
	}
	if hudState.Level.Peek() < 0.99 || hudState.Text.Peek() != "实时字幕" {
		t.Fatalf("expected frame updates applied to HudState, got level=%v text=%q",
			hudState.Level.Peek(), hudState.Text.Peek())
	}
	if hudWin.ignoreMouse {
		t.Fatal("expected HUD interactive (ignoreMouse=false) during recording for cancel button")
	}

	// Multiple redundant Idle snapshots must call Hide() ONLY ONCE.
	for i := 51; i <= 55; i++ {
		p := oc.OnHud(controller.HudSnapshot{Seq: uint64(i), Mode: controller.ModeIdle})
		hudWin.applyHud(oc, p.Seq, hudState)
	}
	if hudWin.hides != 1 {
		t.Fatalf("expected exactly 1 Hide across 5 idle frames, got hides=%d", hudWin.hides)
	}
}

func TestOverlayCoordinatorRejectsStaleSnapshotsAndWindowClosures(t *testing.T) {
	oc := NewOverlayCoordinator(true)
	hudWin := &fakeOverlayWindow{ignoreMouse: true}
	pickWin := &fakeOverlayWindow{}
	floatWin := &fakeOverlayWindow{}
	hudState := NewHudState()

	// 1. Snapshot-level stale rejection: newer Idle (Seq=10) arrives before older Recording (Seq=9).
	pRec := oc.OnHud(controller.HudSnapshot{Seq: 8, Mode: controller.ModeSingle, Recording: true, Text: "正常"})
	hudWin.applyHud(oc, pRec.Seq, hudState)
	pIdle := oc.OnHud(controller.HudSnapshot{Seq: 10, Mode: controller.ModeIdle})
	hudWin.applyHud(oc, pIdle.Seq, hudState)
	if hudWin.visible {
		t.Fatal("expected HUD hidden after Seq=10 Idle")
	}
	pStale := oc.OnHud(controller.HudSnapshot{Seq: 9, Mode: controller.ModeSingle, Recording: true, Text: "迟到旧快照"})
	if pStale.Accepted {
		t.Fatalf("expected stale Seq=9 snapshot rejected after Seq=10, got %+v", pStale)
	}
	if hudWin.visible || hudState.Text.Peek() == "迟到旧快照" {
		t.Fatal("stale snapshot stole back HUD window or overwrote HudState")
	}

	// 2. UI-thread closure reordering: recording closure queued BEFORE idle closure executes AFTER idle.
	p1 := oc.OnHud(controller.HudSnapshot{Seq: 11, Mode: controller.ModeSingle, Recording: true, Text: "旧帧"})
	p2 := oc.OnHud(controller.HudSnapshot{Seq: 12, Mode: controller.ModeIdle})
	if !hudWin.applyHud(oc, p2.Seq, hudState) {
		t.Fatal("latest closure p2 should apply")
	}
	if hudWin.applyHud(oc, p1.Seq, hudState) {
		t.Fatal("stale UI closure p1 must be dropped after p2")
	}
	if hudWin.visible {
		t.Fatal("stale UI closure p1 stole back HUD window")
	}

	// 3. Stale FloatPill sync queued during HUD->Pick handoff must not flicker FloatPill visible.
	f1 := oc.RequestFloatSync(true) // queued while idle
	pickPlan := oc.OnPick(controller.PickSnapshot{
		Seq:  1,
		Mode: controller.ModePick,
		Rows: []controller.CandidateRow{{ProviderID: "doubao", State: controller.RowListen}},
	})
	f2 := oc.RequestFloatSync(true) // queued after Pick became visible
	pickWin.applyPick(oc, pickPlan.Seq)
	floatWin.applyFloat(oc, f2)
	// Delayed stale closure f1 arrives later -> must be dropped!
	if floatWin.applyFloat(oc, f1) {
		t.Fatal("stale FloatPill sync f1 must be dropped")
	}
	if floatWin.visible {
		t.Fatal("stale FloatPill sync stole window while Pick was visible")
	}
}

func TestOverlayCoordinatorHotkeyAndEscConfirmStates(t *testing.T) {
	oc := NewOverlayCoordinator(true)
	hudWin := &fakeOverlayWindow{ignoreMouse: true}
	hudState := NewHudState()

	// Recording -> Esc active (sessionActive=true, picking=false), HUD clickable.
	p := oc.OnHud(controller.HudSnapshot{Seq: 1, Mode: controller.ModeSingle, Recording: true})
	hudWin.applyHud(oc, p.Seq, hudState)
	picking, session := oc.HotkeyState()
	if picking || !session || hudWin.ignoreMouse {
		t.Fatalf("recording state mismatch: picking=%v session=%v ignoreMouse=%v", picking, session, hudWin.ignoreMouse)
	}

	// Stopping -> Esc still active, HUD clickable.
	p = oc.OnHud(controller.HudSnapshot{Seq: 2, Mode: controller.ModeSingle, Processing: true})
	hudWin.applyHud(oc, p.Seq, hudState)
	picking, session = oc.HotkeyState()
	if picking || !session || hudWin.ignoreMouse {
		t.Fatalf("processing state mismatch: picking=%v session=%v ignoreMouse=%v", picking, session, hudWin.ignoreMouse)
	}

	// PendingConfirm -> Enter & Esc active (picking=true, sessionActive=true), HUD clickable.
	p = oc.OnHud(controller.HudSnapshot{Seq: 3, Mode: controller.ModeIdle, PendingConfirm: true, Text: "待确认", Err: controller.FocusChangedWarning})
	hudWin.applyHud(oc, p.Seq, hudState)
	picking, session = oc.HotkeyState()
	if !picking || !session || hudWin.ignoreMouse {
		t.Fatalf("pending confirm state mismatch: picking=%v session=%v ignoreMouse=%v", picking, session, hudWin.ignoreMouse)
	}

	// Error toast (not pending) -> non-interactive click-through, keys not swallowed, HUD visible.
	p = oc.OnHud(controller.HudSnapshot{Seq: 4, Mode: controller.ModeIdle, Err: "没有识别到内容"})
	hudWin.applyHud(oc, p.Seq, hudState)
	picking, session = oc.HotkeyState()
	if picking || session || !hudWin.ignoreMouse || !hudWin.visible {
		t.Fatalf("error toast state mismatch: picking=%v session=%v ignoreMouse=%v visible=%v",
			picking, session, hudWin.ignoreMouse, hudWin.visible)
	}

	// Compare active -> sessionActive=true, picking=false.
	p = oc.OnHud(controller.HudSnapshot{Seq: 5, Mode: controller.ModeIdle})
	hudWin.applyHud(oc, p.Seq, hudState)
	picking, session = oc.SetCompareActive(true)
	if picking || !session {
		t.Fatalf("compare active state mismatch: picking=%v session=%v", picking, session)
	}
	picking, session = oc.SetCompareActive(false)
	if picking || session {
		t.Fatalf("idle after compare mismatch: picking=%v session=%v", picking, session)
	}
}

func TestOverlayCoordinatorPickCaretPreservedWhenTwoFramesArriveBeforeUI(t *testing.T) {
	oc := NewOverlayCoordinator(true)
	pickWin := &fakeOverlayWindow{}

	// Frame 1 arrives (hidden -> visible) and captures the real caret anchor.
	wantCaret := platform.CaretRect{X: 420, Y: 260, W: 2, H: 18}
	p1 := oc.OnPick(controller.PickSnapshot{
		Seq:  1,
		Mode: controller.ModePick,
		Rows: []controller.CandidateRow{{ProviderID: "a", State: controller.RowListen}},
	})
	if !p1.Accepted || !p1.Show || !p1.VisChanged || !p1.NeedCaret {
		t.Fatalf("expected frame 1 to request caret capture, got %+v", p1)
	}
	oc.SetPickCaret(p1.VisEpoch, wantCaret, true)

	// Frame 2 arrives BEFORE the main UI thread consumes frame 1 (VisChanged=false, NeedCaret=false).
	p2 := oc.OnPick(controller.PickSnapshot{
		Seq:  2,
		Mode: controller.ModePick,
		Rows: []controller.CandidateRow{{ProviderID: "a", Text: "实时候选", State: controller.RowListen}},
	})
	if !p2.Accepted || !p2.Show || p2.VisChanged || p2.NeedCaret {
		t.Fatalf("expected frame 2 steady-state plan, got %+v", p2)
	}

	// Main UI thread runs frame 1 closure -> superseded and dropped.
	if _, ok := pickWin.applyPick(oc, p1.Seq); ok {
		t.Fatal("expected superseded frame 1 closure to be dropped")
	}
	// Main UI thread runs frame 2 closure -> performs actual first Show WITH frame 1's valid caret anchor!
	act2, ok := pickWin.applyPick(oc, p2.Seq)
	if !ok || !act2.Show || !act2.CaretReady || !act2.HasCaret || act2.Caret != wantCaret {
		t.Fatalf("expected frame 2 first Show to preserve valid caret %+v, got ok=%v act=%+v", wantCaret, ok, act2)
	}

	// Row count change later in the same Pick session still receives the preserved caret anchor.
	p3 := oc.OnPick(controller.PickSnapshot{
		Seq:  3,
		Mode: controller.ModePick,
		Rows: []controller.CandidateRow{
			{ProviderID: "a", Text: "实时候选", State: controller.RowFinal},
			{ProviderID: "b", Text: "候选二", State: controller.RowFinal},
		},
	})
	act3, ok := pickWin.applyPick(oc, p3.Seq)
	if !ok || act3.Show || !act3.RowCountChanged || !act3.HasCaret || act3.Caret != wantCaret {
		t.Fatalf("expected row count resize to reuse caret %+v, got ok=%v act=%+v", wantCaret, ok, act3)
	}

	// Hiding Pick and opening a new Pick session resets caret and rejects stale SetPickCaret from old epoch.
	pHide := oc.OnPick(controller.PickSnapshot{Seq: 4, Mode: controller.ModeIdle})
	pickWin.applyPick(oc, pHide.Seq)

	pNext1 := oc.OnPick(controller.PickSnapshot{
		Seq:  5,
		Mode: controller.ModePick,
		Rows: []controller.CandidateRow{{ProviderID: "a", State: controller.RowListen}},
	})
	if !pNext1.NeedCaret || pNext1.VisEpoch == p1.VisEpoch {
		t.Fatalf("expected fresh VisEpoch and NeedCaret=true for new Pick session, got %+v", pNext1)
	}
	// Stale SetPickCaret with old epoch must be ignored.
	oc.SetPickCaret(p1.VisEpoch, wantCaret, true)

	// If frame 2 reaches UI thread BEFORE SetPickCaret finishes for the new epoch, CaretReady is false
	// so main.go probes backend.Caret() right at actual first Show.
	pNext2 := oc.OnPick(controller.PickSnapshot{
		Seq:  6,
		Mode: controller.ModePick,
		Rows: []controller.CandidateRow{{ProviderID: "a", Text: "新会话", State: controller.RowListen}},
	})
	actNext, ok := pickWin.applyPick(oc, pNext2.Seq)
	if !ok || !actNext.Show || actNext.CaretReady || actNext.HasCaret {
		t.Fatalf("expected CaretReady=false when new epoch caret not yet recorded, got ok=%v act=%+v", ok, actNext)
	}
}
