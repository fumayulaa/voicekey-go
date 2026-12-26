package ui

import (
	"sync"

	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/platform"
)

// HudShouldShow reports whether the floating HUD overlay must be visible for snap.
// Recording, stopping/processing, pending confirmation, and transient error toasts
// all display the HUD and must mutually exclude the persistent FloatPill capsule.
func HudShouldShow(snap controller.HudSnapshot) bool {
	return snap.Mode == controller.ModeSingle ||
		snap.Recording ||
		snap.Processing ||
		snap.PendingConfirm ||
		snap.Err != ""
}

// HudIsActiveSession reports whether snap represents an active single-channel session
// (recording or finalizing) where Esc / cancel actions apply.
func HudIsActiveSession(snap controller.HudSnapshot) bool {
	return snap.Mode == controller.ModeSingle || snap.Recording || snap.Processing
}

// HudIsInteractive reports whether the HUD should accept mouse clicks (cancel, confirm, dismiss).
func HudIsInteractive(snap controller.HudSnapshot) bool {
	return snap.PendingConfirm || snap.Recording || snap.Processing
}

// PickShouldShow reports whether the multi-channel Pick candidate window must be visible.
func PickShouldShow(snap controller.PickSnapshot) bool {
	return snap.Mode == controller.ModePick && len(snap.Rows) > 0
}

// HudPlan summarizes state transitions produced by one controller HudSnapshot.
type HudPlan struct {
	Accepted       bool
	Seq            uint64
	Show           bool
	Interactive    bool
	VisChanged     bool
	ActiveChanged  bool
	PendingChanged bool
	Picking        bool
	SessionActive  bool
}

// HudWindowAction describes the exact UI-thread operations required for a non-stale HUD update.
type HudWindowAction struct {
	Snap              controller.HudSnapshot
	Visible           bool
	Show              bool
	Hide              bool
	UpdateIgnoreMouse bool
	IgnoreMouse       bool
}

// PickPlan summarizes state transitions produced by one controller PickSnapshot.
type PickPlan struct {
	Accepted      bool
	Seq           uint64
	VisEpoch      uint64
	Show          bool
	VisChanged    bool
	NeedCaret     bool
	Picking       bool
	SessionActive bool
}

// PickWindowAction describes the exact UI-thread operations required for a non-stale Pick update.
type PickWindowAction struct {
	Snap            controller.PickSnapshot
	VisEpoch        uint64
	Visible         bool
	Show            bool
	Hide            bool
	RowCountChanged bool
	RowCount        int
	Caret           platform.CaretRect
	HasCaret        bool
	CaretReady      bool
}

// FloatWindowAction describes the exact UI-thread operations required for a non-stale FloatPill sync.
type FloatWindowAction struct {
	Visible bool
	Show    bool
	Hide    bool
}

// OverlayCoordinator coordinates mutual exclusion, transition-only Show/Hide calls,
// hotkey picking/session flags, and stale-snapshot rejection across HUD, Pick, and FloatPill.
// All state methods are thread-safe and completely headless-testable.
type OverlayCoordinator struct {
	mu sync.Mutex

	hudSeq          uint64
	pickSeq         uint64
	floatSeq        uint64
	lastHudSnapSeq  uint64
	lastPickSnapSeq uint64

	hudSnap        controller.HudSnapshot
	hudVisible     bool
	hudActive      bool
	hudPending     bool
	hudInteractive bool

	pickSnap       controller.PickSnapshot
	pickVisible    bool
	pickVisEpoch   uint64
	pickCaret      platform.CaretRect
	pickHasCaret   bool
	pickCaretReady bool

	compareActive   bool
	alwaysShowFloat bool

	hudWinVisible      bool
	hudIgnoreMouseInit bool
	hudWinIgnoreMouse  bool
	pickWinVisible     bool
	pickWinRowCount    int
	floatWinVisible    bool
}

// NewOverlayCoordinator constructs an OverlayCoordinator with the initial AlwaysShowFloat preference.
func NewOverlayCoordinator(alwaysShowFloat bool) *OverlayCoordinator {
	return &OverlayCoordinator{
		alwaysShowFloat:   alwaysShowFloat,
		hudWinIgnoreMouse: true,
	}
}

func (oc *OverlayCoordinator) hotkeyStateLocked() (picking, sessionActive bool) {
	picking = oc.pickVisible || oc.hudPending
	sessionActive = oc.pickVisible || oc.hudActive || oc.hudPending || oc.compareActive
	return picking, sessionActive
}

// HotkeyState returns the current (picking, sessionActive) flags for HotkeyMachine.
func (oc *OverlayCoordinator) HotkeyState() (picking, sessionActive bool) {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	return oc.hotkeyStateLocked()
}

// OnHud ingests a controller HudSnapshot, rejecting out-of-order snapshots (when Seq > 0)
// and recording visibility/activity transitions atomically.
func (oc *OverlayCoordinator) OnHud(snap controller.HudSnapshot) HudPlan {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if snap.Seq != 0 && snap.Seq < oc.lastHudSnapSeq {
		picking, sessionActive := oc.hotkeyStateLocked()
		return HudPlan{Accepted: false, Picking: picking, SessionActive: sessionActive}
	}
	if snap.Seq != 0 {
		oc.lastHudSnapSeq = snap.Seq
	}

	show := HudShouldShow(snap)
	active := HudIsActiveSession(snap)
	interactive := HudIsInteractive(snap)

	visChanged := oc.hudVisible != show
	activeChanged := oc.hudActive != active
	pendingChanged := oc.hudPending != snap.PendingConfirm

	oc.hudSeq++
	seq := oc.hudSeq
	oc.hudSnap = snap
	oc.hudVisible = show
	oc.hudActive = active
	oc.hudPending = snap.PendingConfirm
	oc.hudInteractive = interactive

	picking, sessionActive := oc.hotkeyStateLocked()
	return HudPlan{
		Accepted:       true,
		Seq:            seq,
		Show:           show,
		Interactive:    interactive,
		VisChanged:     visChanged,
		ActiveChanged:  activeChanged,
		PendingChanged: pendingChanged,
		Picking:        picking,
		SessionActive:  sessionActive,
	}
}

// ResolveHudWindow computes the UI-thread window action for a previously scheduled OnHud plan.
// Returns ok=false if a newer HUD snapshot has already superseded seq.
func (oc *OverlayCoordinator) ResolveHudWindow(seq uint64, actualVisible bool) (HudWindowAction, bool) {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if seq < oc.hudSeq {
		return HudWindowAction{}, false
	}

	wantShow := oc.hudVisible
	wantIgnoreMouse := !oc.hudInteractive
	updateIgnore := !oc.hudIgnoreMouseInit || wantIgnoreMouse != oc.hudWinIgnoreMouse
	oc.hudIgnoreMouseInit = true
	oc.hudWinIgnoreMouse = wantIgnoreMouse

	var needShow, needHide bool
	if wantShow {
		if !actualVisible || !oc.hudWinVisible {
			needShow = true
		}
		oc.hudWinVisible = true
	} else {
		if actualVisible || oc.hudWinVisible {
			needHide = true
		}
		oc.hudWinVisible = false
	}

	return HudWindowAction{
		Snap:              oc.hudSnap,
		Visible:           wantShow,
		Show:              needShow,
		Hide:              needHide,
		UpdateIgnoreMouse: updateIgnore,
		IgnoreMouse:       wantIgnoreMouse,
	}, true
}

// OnPick ingests a controller PickSnapshot, rejecting out-of-order snapshots (when Seq > 0)
// and recording visibility transitions atomically.
func (oc *OverlayCoordinator) OnPick(snap controller.PickSnapshot) PickPlan {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if snap.Seq != 0 && snap.Seq < oc.lastPickSnapSeq {
		picking, sessionActive := oc.hotkeyStateLocked()
		return PickPlan{Accepted: false, Picking: picking, SessionActive: sessionActive}
	}
	if snap.Seq != 0 {
		oc.lastPickSnapSeq = snap.Seq
	}

	show := PickShouldShow(snap)
	visChanged := oc.pickVisible != show
	needCaret := false
	if show && visChanged {
		oc.pickVisEpoch++
		oc.pickCaret = platform.CaretRect{}
		oc.pickHasCaret = false
		oc.pickCaretReady = false
		needCaret = true
	} else if !show && visChanged {
		oc.pickCaret = platform.CaretRect{}
		oc.pickHasCaret = false
		oc.pickCaretReady = false
	}

	oc.pickSeq++
	seq := oc.pickSeq
	oc.pickSnap = snap
	oc.pickVisible = show
	visEpoch := oc.pickVisEpoch

	picking, sessionActive := oc.hotkeyStateLocked()
	return PickPlan{
		Accepted:      true,
		Seq:           seq,
		VisEpoch:      visEpoch,
		Show:          show,
		VisChanged:    visChanged,
		NeedCaret:     needCaret,
		Picking:       picking,
		SessionActive: sessionActive,
	}
}

// SetPickCaret records the captured caret anchor for the given Pick visibility epoch
// so that even if the first frame's UI closure is superseded by a later frame before
// the main thread runs, the winning Show action still positions at the valid caret.
func (oc *OverlayCoordinator) SetPickCaret(visEpoch uint64, caret platform.CaretRect, hasCaret bool) {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	if oc.pickVisible && oc.pickVisEpoch == visEpoch {
		oc.pickCaret = caret
		oc.pickHasCaret = hasCaret
		oc.pickCaretReady = true
	}
}

// ResolvePickWindow computes the UI-thread window action for a previously scheduled OnPick plan.
// Returns ok=false if a newer Pick snapshot has already superseded seq.
func (oc *OverlayCoordinator) ResolvePickWindow(seq uint64, actualVisible bool) (PickWindowAction, bool) {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if seq < oc.pickSeq {
		return PickWindowAction{}, false
	}

	wantShow := oc.pickVisible
	rowCount := len(oc.pickSnap.Rows)
	var needShow, needHide, rowChanged bool
	if wantShow {
		if !actualVisible || !oc.pickWinVisible {
			needShow = true
		} else if rowCount != oc.pickWinRowCount {
			rowChanged = true
		}
		oc.pickWinVisible = true
		oc.pickWinRowCount = rowCount
	} else {
		if actualVisible || oc.pickWinVisible {
			needHide = true
		}
		oc.pickWinVisible = false
		oc.pickWinRowCount = 0
	}

	return PickWindowAction{
		Snap:            oc.pickSnap,
		VisEpoch:        oc.pickVisEpoch,
		Visible:         wantShow,
		Show:            needShow,
		Hide:            needHide,
		RowCountChanged: rowChanged,
		RowCount:        rowCount,
		Caret:           oc.pickCaret,
		HasCaret:        oc.pickHasCaret,
		CaretReady:      oc.pickCaretReady,
	}, true
}

// SetCompareActive updates whether side-by-side Compare mode is running.
func (oc *OverlayCoordinator) SetCompareActive(active bool) (picking, sessionActive bool) {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	oc.compareActive = active
	return oc.hotkeyStateLocked()
}

// FloatShouldShow reports whether the persistent FloatPill capsule should currently be visible.
func (oc *OverlayCoordinator) FloatShouldShow() bool {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	return oc.alwaysShowFloat && !oc.hudVisible && !oc.pickVisible
}

// RequestFloatSync records the latest AlwaysShowFloat preference and returns a monotonic
// sequence number for ResolveFloatWindow on the UI thread.
func (oc *OverlayCoordinator) RequestFloatSync(alwaysShowFloat bool) uint64 {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	oc.alwaysShowFloat = alwaysShowFloat
	oc.floatSeq++
	return oc.floatSeq
}

// ResolveFloatWindow computes the UI-thread Show/Hide transition for the persistent FloatPill
// capsule using the latest HUD/Pick/AlwaysShowFloat state. Returns ok=false if superseded.
func (oc *OverlayCoordinator) ResolveFloatWindow(seq uint64, actualVisible bool) (FloatWindowAction, bool) {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if seq < oc.floatSeq {
		return FloatWindowAction{}, false
	}

	wantShow := oc.alwaysShowFloat && !oc.hudVisible && !oc.pickVisible
	var needShow, needHide bool
	if wantShow {
		if !actualVisible || !oc.floatWinVisible {
			needShow = true
		}
		oc.floatWinVisible = true
	} else {
		if actualVisible || oc.floatWinVisible {
			needHide = true
		}
		oc.floatWinVisible = false
	}

	return FloatWindowAction{
		Visible: wantShow,
		Show:    needShow,
		Hide:    needHide,
	}, true
}
