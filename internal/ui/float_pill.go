package ui

import (
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	FloatPillWidth        = 204
	FloatPillHeight       = 36
	FloatPillCornerRadius = 18
)

// FloatPillState holds reactive signals driving the persistent non-activating
// floating capsule (TaroBird / Wispr-style always-on-top mini dock).
type FloatPillState struct {
	ChannelLabel      *ui.Signal[string]
	Paused            *ui.Signal[bool]
	Recording         *ui.Signal[bool]
	Processing        *ui.Signal[bool]
	Theme             *ui.Signal[string]
	OnToggleDictation func()
	OnCancel          func()
	OnOpenSettings    func()
	OnHide            func()
}

// NewFloatPillState initializes FloatPillState with safe defaults.
func NewFloatPillState() *FloatPillState {
	return &FloatPillState{
		ChannelLabel: ui.NewSignal("点击说话"),
		Paused:       ui.NewSignal(false),
		Recording:    ui.NewSignal(false),
		Processing:   ui.NewSignal(false),
		Theme:        ui.NewSignal("system"),
	}
}

// FloatPillWindowOptions returns a compact, frameless, always-on-top floating
// capsule that never steals keyboard focus when clicked or dragged.
func FloatPillWindowOptions() mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:         "VoiceKey 悬浮胶囊",
		Width:         FloatPillWidth,
		Height:        FloatPillHeight,
		Panel:         true,
		DisableFocus:  true,
		Frameless:     true,
		Transparent:   true,
		AlwaysOnTop:   true,
		SkipTaskbar:   true,
		DisableResize: true,
		DisableShadow: false,
		CornerRadius:  FloatPillCornerRadius,
		Hidden:        true,
	}
}

// PositionFloatPillWindow anchors the persistent floating capsule near the
// bottom-center of the active display's work area.
func PositionFloatPillWindow(w *mygo.Window) {
	PositionFloatPillWindowAt(w, nil, nil)
}

// PositionFloatPillWindowAt restores a saved (x, y) position if provided and
// clamps it inside the nearest display's work area so the capsule can never be
// stranded off-screen after monitor layout changes.
func PositionFloatPillWindowAt(w *mygo.Window, savedX, savedY *int) {
	if w == nil {
		return
	}
	var d mygo.Display
	if savedX != nil && savedY != nil {
		d = displayNearestOrActive(mygo.Point{X: *savedX + FloatPillWidth/2, Y: *savedY + FloatPillHeight/2})
	} else {
		d = activeDisplay()
	}
	wa := d.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		return
	}
	x := wa.X + (wa.Width-FloatPillWidth)/2
	y := wa.Y + wa.Height - FloatPillHeight - 18
	if savedX != nil && savedY != nil {
		x = *savedX
		y = *savedY
	}
	x, y = clampRectToWorkArea(x, y, FloatPillWidth, FloatPillHeight, wa, 8)
	w.SetBounds(mygo.Rectangle{
		X:      x,
		Y:      y,
		Width:  FloatPillWidth,
		Height: FloatPillHeight,
	})
}

func displayNearestOrActive(pt mygo.Point) mygo.Display {
	defer func() { _ = recover() }()
	d := mygo.Screen.DisplayNearestPoint(pt)
	if d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
		return d
	}
	return activeDisplay()
}

func clampRectToWorkArea(x, y, w, h int, wa mygo.Rectangle, margin int) (int, int) {
	minX := wa.X + margin
	maxX := wa.X + wa.Width - w - margin
	if maxX < minX {
		maxX = minX
	}
	if x < minX {
		x = minX
	} else if x > maxX {
		x = maxX
	}
	minY := wa.Y + margin
	maxY := wa.Y + wa.Height - h - margin
	if maxY < minY {
		maxY = minY
	}
	if y < minY {
		y = minY
	} else if y > maxY {
		y = maxY
	}
	return x, y
}

// FloatPillView renders the compact persistent floating capsule with:
// - Left full-height 6-dot native drag handle (DragWindow)
// - Center non-activating click-to-dictate / cancel button with live status dot
// - Right settings shortcut (⚙) and one-click dismiss/hide button (×)
func FloatPillView(state *FloatPillState) func() {
	return func() {
		ui.Dynamic(func() {
			theme := "system"
			if state.Theme != nil {
				theme = state.Theme.Get()
			}
			pal := overlayPaletteForTheme(theme)

			ui.Box().
				Style(s.Of(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.PaddingX(6),
					s.Background(pal.Bg),
					s.Radius(FloatPillCornerRadius),
					s.BorderWidth(1),
					s.BorderColor(pal.Border),
				)).
				Children(func() {
					ui.Row().
						Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(2), s.Align(s.Center))).
						Children(func() {
							// Left: full-height 6-dot drag grip (generous 24x34 hit target)
							ui.Box().
								Style(s.Of(
									s.Width(24),
									s.Height(34),
									s.NoShrink(true),
									s.Cursor(s.CursorGrab),
								)).
								DragWindow().
								Draw(func(p *ui.Painter, r ui.Rect) {
									cx := r.X + r.W*0.5
									cy := r.Y + r.H*0.5
									for _, dx := range []float32{-2.5, 2.5} {
										for _, dy := range []float32{-4.5, 0, 4.5} {
											p.Fill(ui.Rect{X: cx + dx - 1, Y: cy + dy - 1, W: 2, H: 2}, pal.GripDot, 1)
										}
									}
								})

							// Center: click to start/stop dictation (or cancel if processing) without stealing focus
							ui.Box().
								Style(s.Of(
									s.Grow(1),
									s.MinWidth(0),
									s.Height(26),
									s.PaddingX(6),
									s.Radius(13),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(pal.BtnMuted)),
								)).
								OnClick(func() {
									if state.Processing != nil && state.Processing.Peek() && state.OnCancel != nil {
										state.OnCancel()
										return
									}
									if state.OnToggleDictation != nil {
										state.OnToggleDictation()
									}
								}).
								Children(func() {
									ui.Row().
										Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(6), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.ClipX))).
										Children(func() {
											ui.Box().
												Style(s.Of(s.Width(7), s.Height(7), s.NoShrink(true), s.Radius(4))).
												Draw(func(p *ui.Painter, r ui.Rect) {
													c := waveCyan
													if state.Recording.Peek() {
														c = waveMagenta
													} else if state.Processing != nil && state.Processing.Peek() {
														c = hudWarnColor
													} else if state.Paused.Peek() {
														c = hudWarnColor
													}
													p.Fill(r, c, 4)
												})

											ui.Text(func() string {
												if state.Recording.Get() {
													return "聆听中…"
												}
												if state.Processing != nil && state.Processing.Get() {
													return "识别中…"
												}
												if state.Paused.Get() {
													return "已暂停"
												}
												lbl := strings.TrimSpace(state.ChannelLabel.Get())
												if lbl == "" {
													return "点击说话"
												}
												return lbl
											}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain), s.SingleLine(true)))
										})
								})

							// Right-1: compact Settings button
							ui.Box().
								Style(s.Of(
									s.Width(24),
									s.Height(24),
									s.NoShrink(true),
									s.Radius(12),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(pal.BtnMuted)),
								)).
								OnClick(func() {
									if state.OnOpenSettings != nil {
										state.OnOpenSettings()
									}
								}).
								Children(func() {
									ui.Row().
										Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center))).
										Children(func() {
											ui.Text("⚙").Style(s.Of(s.FontSize(12.5), s.TextColor(pal.TextMute), s.SingleLine(true)))
										})
								})

							// Right-2: one-click dismiss/hide button (×)
							ui.Box().
								Style(s.Of(
									s.Width(22),
									s.Height(22),
									s.NoShrink(true),
									s.Radius(11),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(pal.BtnHover)),
								)).
								OnClick(func() {
									if state.OnHide != nil {
										state.OnHide()
									}
								}).
								Children(func() {
									ui.Row().
										Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center))).
										Children(func() {
											ui.Text("×").Style(s.Of(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(pal.TextMute), s.SingleLine(true)))
										})
								})
						})
				})
		})
	}
}
