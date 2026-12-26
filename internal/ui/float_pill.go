package ui

import (
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	FloatPillWidth        = 176
	FloatPillHeight       = 36
	FloatPillCornerRadius = 18
)

// FloatPillState holds reactive signals driving the persistent non-activating
// floating capsule (TaroBird / Wispr-style always-on-top mini dock).
type FloatPillState struct {
	ChannelLabel      *ui.Signal[string]
	Paused            *ui.Signal[bool]
	Recording         *ui.Signal[bool]
	OnToggleDictation func()
	OnOpenSettings    func()
}

// NewFloatPillState initializes FloatPillState with safe defaults.
func NewFloatPillState() *FloatPillState {
	return &FloatPillState{
		ChannelLabel: ui.NewSignal("点击说话"),
		Paused:       ui.NewSignal(false),
		Recording:    ui.NewSignal(false),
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
	if w == nil {
		return
	}
	d := activeDisplay()
	wa := d.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		return
	}
	x := wa.X + (wa.Width-FloatPillWidth)/2
	y := wa.Y + wa.Height - FloatPillHeight - 18
	if x < wa.X+8 {
		x = wa.X + 8
	}
	if y < wa.Y+8 {
		y = wa.Y + 8
	}
	w.SetBounds(mygo.Rectangle{
		X:      x,
		Y:      y,
		Width:  FloatPillWidth,
		Height: FloatPillHeight,
	})
}

// FloatPillView renders the compact persistent floating capsule with:
// - Left 6-dot native drag handle (DragWindow)
// - Center non-activating click-to-dictate button with live status dot
// - Right settings shortcut button
func FloatPillView(state *FloatPillState) func() {
	gripDot := s.Hex("#5b6475")
	return func() {
		ui.Box().
			Style(s.Of(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.PaddingX(8),
				s.Background(hudBgColor),
				s.Radius(FloatPillCornerRadius),
				s.BorderWidth(1),
				s.BorderColor(hudBorder),
			)).
			Children(func() {
				ui.Row().
					Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(4), s.Align(s.Center))).
					Children(func() {
						// Left: 6-dot drag grip (native frameless window drag)
						ui.Box().
							Style(s.Of(
								s.Width(16),
								s.Height(24),
								s.NoShrink(true),
								s.Cursor(s.CursorGrab),
							)).
							DragWindow().
							Draw(func(p *ui.Painter, r ui.Rect) {
								cx := r.X + r.W*0.5
								cy := r.Y + r.H*0.5
								for _, dx := range []float32{-2.5, 2.5} {
									for _, dy := range []float32{-4.5, 0, 4.5} {
										p.Fill(ui.Rect{X: cx + dx - 1, Y: cy + dy - 1, W: 2, H: 2}, gripDot, 1)
									}
								}
							})

						// Center: click to start/stop dictation without stealing focus
						ui.Box().
							Style(s.Of(
								s.Grow(1),
								s.MinWidth(0),
								s.Height(26),
								s.PaddingX(8),
								s.Radius(13),
								s.Cursor(s.CursorPointer),
								s.Hover(s.Background(hudBtnMuted)),
							)).
							OnClick(func() {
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
												} else if state.Paused.Peek() {
													c = hudWarnColor
												}
												p.Fill(r, c, 4)
											})

										ui.Text(func() string {
											if state.Recording.Get() {
												return "聆听中…"
											}
											if state.Paused.Get() {
												return "已暂停"
											}
											lbl := strings.TrimSpace(state.ChannelLabel.Get())
											if lbl == "" {
												return "点击说话"
											}
											return lbl
										}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(hudTextMain), s.SingleLine(true)))
									})
							})

						// Right: compact Settings button
						ui.Box().
							Style(s.Of(
								s.Width(24),
								s.Height(24),
								s.NoShrink(true),
								s.Radius(12),
								s.Cursor(s.CursorPointer),
								s.Hover(s.Background(hudBtnMuted)),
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
										ui.Text("⚙").Style(s.Of(s.FontSize(12.5), s.TextColor(hudTextMute), s.SingleLine(true)))
									})
							})
					})
			})
	}
}
