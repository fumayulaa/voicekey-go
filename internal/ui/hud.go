// Package ui implements the complete native desktop UI for voicekey-go using
// egoist/mygo@v1.0.0-beta.16 (HUD pill, Pick candidate panel, Settings &
// Onboarding, DeepLink confirmation modal, and system tray).
package ui

import (
	"math"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/controller"
)

const (
	HudWidth            = 680
	HudHeight           = 120
	HudCornerRadius     = 23
	HudStreamWindowRune = 23
)

var (
	waveCyan      = s.Hex("#22c3ff")
	waveViolet    = s.Hex("#7b5cff")
	waveMagenta   = s.Hex("#ff3d8b")
	hudBgColor    = s.Hex("#11131a")
	hudWaveWellBg = s.Hex("#171a24")
	hudBorder     = s.Hex("#2b3042")
	hudTextMain   = s.Hex("#f4f6fb")
	hudTextMute   = s.Hex("#98a2b3")
	hudErrColor   = s.Hex("#ff5c72")
	hudWarnColor  = s.Hex("#ffb547")
	hudBtnBg      = s.Hex("#273252")
	hudBtnMuted   = s.Hex("#1d2130")
	hudPillBg     = s.Hex("#1e2436")
)

// HudState holds reactive signals driving the floating HUD pill.
type HudState struct {
	Recording        *ui.Signal[bool]
	StreamTyping     *ui.Signal[bool]
	ProviderLabel    *ui.Signal[string]
	PendingConfirm   *ui.Signal[bool]
	Level            *ui.Signal[float32]
	Text             *ui.Signal[string]
	Err              *ui.Signal[string]
	Mode             *ui.Signal[string]
	Phase            *ui.Signal[float64]
	OnConfirmPending func()
	OnDismissPending func()
}

// NewHudState initializes HUD signals with idle defaults.
func NewHudState() *HudState {
	return &HudState{
		Recording:      ui.NewSignal(false),
		StreamTyping:   ui.NewSignal(false),
		ProviderLabel:  ui.NewSignal(""),
		PendingConfirm: ui.NewSignal(false),
		Level:          ui.NewSignal[float32](0),
		Text:           ui.NewSignal(""),
		Err:            ui.NewSignal(""),
		Mode:           ui.NewSignal("idle"),
		Phase:          ui.NewSignal[float64](0),
	}
}

// Apply updates HudState from a controller snapshot.
func (st *HudState) Apply(snap controller.HudSnapshot) {
	st.Mode.Set(snap.Mode.String())
	st.Recording.Set(snap.Recording)
	st.StreamTyping.Set(snap.StreamTyping)
	st.ProviderLabel.Set(snap.ProviderLabel)
	st.PendingConfirm.Set(snap.PendingConfirm)
	st.Level.Set(snap.Level)
	if snap.Text != "" || !snap.Recording {
		st.Text.Set(snap.Text)
	}
	st.Err.Set(snap.Err)
}

// FormatStreamingPreview keeps the newest tail of a live streaming dictation transcript
// visible inside a single-line pill (preventing right-edge clipping on long sentences)
// and appends a live streaming caret when streamTyping is active during recording.
func FormatStreamingPreview(text string, recording, streamTyping bool, maxRunes int) string {
	if text == "" {
		return ""
	}
	if maxRunes <= 4 {
		maxRunes = HudStreamWindowRune
	}
	runes := []rune(text)
	out := text
	if len(runes) > maxRunes {
		out = "…" + string(runes[len(runes)-(maxRunes-1):])
	}
	if recording && streamTyping {
		out += " ▍"
	}
	return out
}

func activeDisplay() mygo.Display {
	defer func() { _ = recover() }()
	pt := mygo.Screen.CursorScreenPoint()
	d := mygo.Screen.DisplayNearestPoint(pt)
	if d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
		return d
	}
	return mygo.Screen.PrimaryDisplay()
}

// PositionHudWindow places the 680x120 HUD pill near the bottom-center of the active display's work area.
func PositionHudWindow(w *mygo.Window) {
	if w == nil {
		return
	}
	d := activeDisplay()
	wa := d.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		return
	}
	x := wa.X + (wa.Width-HudWidth)/2
	y := wa.Y + wa.Height - HudHeight - 28
	if x < wa.X+8 {
		x = wa.X + 8
	}
	if y < wa.Y+8 {
		y = wa.Y + 8
	}
	w.SetBounds(mygo.Rectangle{
		X:      x,
		Y:      y,
		Width:  HudWidth,
		Height: HudHeight,
	})
}

// HudWindowOptions returns the exact non-activating click-through pill options.
func HudWindowOptions() mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:             "VoiceKey HUD",
		Width:             HudWidth,
		Height:            HudHeight,
		Panel:             true,
		DisableFocus:      true,
		IgnoreMouseEvents: true,
		Frameless:         true,
		Transparent:       true,
		AlwaysOnTop:       true,
		SkipTaskbar:       true,
		DisableResize:     true,
		DisableShadow:     false,
		CornerRadius:      HudCornerRadius,
		Hidden:            true,
	}
}

// HudView renders the 680x120 pill with a custom 60fps 3-wave gradient Painter
// (#22c3ff -> #7b5cff -> #ff3d8b), live streaming transcript preview with tail-windowing,
// engine/mode pill badge, and non-activating click/keyboard confirmation controls on focus change.
// All signal reads inside Draw strictly use .Peek() (zero reactive .Get()).
func HudView(state *HudState) func() {
	grad := ui.LinearGradient{
		Angle: 90,
		Stops: []ui.GradientStop{
			{Color: waveCyan, At: 0.0},
			{Color: waveViolet, At: 0.5},
			{Color: waveMagenta, At: 1.0},
		},
	}

	return func() {
		ui.Shortcut(0, ui.KeyEnter, func() {
			if state.PendingConfirm.Peek() && state.OnConfirmPending != nil {
				state.OnConfirmPending()
			}
		})
		ui.Shortcut(0, ui.KeyEscape, func() {
			if state.PendingConfirm.Peek() && state.OnDismissPending != nil {
				state.OnDismissPending()
			}
		})

		ui.Box().
			Style(s.Of(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.PaddingX(18),
				s.PaddingY(14),
				s.Background(hudBgColor),
				s.Radius(HudCornerRadius),
				s.BorderWidth(1),
				s.BorderColor(hudBorder),
			)).
			Children(func() {
				ui.Row().
					Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(16), s.Align(s.Center))).
					Children(func() {
						// Left: 60fps 3-wave gradient visualizer inside subtle recessed acoustic well.
						ui.Box().
							Style(s.Of(
								s.Width(182),
								s.Height(72),
								s.Radius(14),
								s.Background(hudWaveWellBg),
								s.BorderWidth(1),
								s.BorderColor(hudBorder),
							)).
							Draw(func(p *ui.Painter, r ui.Rect) {
								recording := state.Recording.Peek()
								level := state.Level.Peek()
								phase := state.Phase.Peek()
								errText := state.Err.Peek()
								pending := state.PendingConfirm.Peek()

								p.AnimationFrameRate(60)
								if recording {
									state.Phase.Set(phase + 0.14)
									p.RepaintAfter(16 * time.Millisecond)
								}

								padX := float32(10.0)
								innerW := r.W - padX*2
								if innerW <= 8 {
									return
								}
								cy := r.Y + r.H*0.5

								// Subtle center reference line
								p.Fill(ui.Rect{X: r.X + padX, Y: cy - 0.5, W: innerW, H: 1}, s.Hex("#252a3a"), 0)

								ampBase := float32(5.5)
								if recording {
									ampBase = 7.5 + level*21.0
								} else if pending {
									ampBase = 4.5
								} else if errText != "" {
									ampBase = 3.0
								}

								for w := range 3 {
									var path ui.Path
									freq := 0.052 + float64(w)*0.017
									phaseOff := phase + float64(w)*1.45
									amp := ampBase * (1.0 - float32(w)*0.22)
									steps := 40
									for i := 0; i <= steps; i++ {
										t := float32(i) / float32(steps)
										x := r.X + padX + t*innerW
										env := float32(math.Sin(float64(t) * math.Pi))
										y := cy + float32(math.Sin(float64(x)*freq+phaseOff))*amp*env
										if i == 0 {
											path.MoveTo(x, y)
										} else {
											path.LineTo(x, y)
										}
									}
									strokeW := float32(2.8 - float32(w)*0.55)
									p.StrokePathGradient(&path, strokeW, grad)
								}
							})

						// Right: live streaming transcript preview + status/engine badges + pending actions.
						ui.Column().
							Style(s.Of(s.Grow(1), s.Gap(6))).
							Children(func() {
								ui.Row().
									Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).
									Children(func() {
										ui.Row().
											Style(s.Of(s.Gap(8), s.Align(s.Center))).
											Children(func() {
												ui.Box().
													Style(s.Of(s.Width(8), s.Height(8), s.Radius(4))).
													Draw(func(p *ui.Painter, r ui.Rect) {
														c := waveCyan
														if state.PendingConfirm.Peek() {
															c = hudWarnColor
														} else if state.Err.Peek() != "" {
															c = hudErrColor
														} else if state.Recording.Peek() {
															c = waveMagenta
														}
														p.Fill(r, c, 4)
													})

												ui.Text(func() string {
													if state.PendingConfirm.Get() {
														if errStr := state.Err.Get(); errStr != "" {
															return errStr
														}
														return controller.FocusChangedWarning
													}
													if state.Err.Get() != "" {
														return "识别提示"
													}
													if state.Recording.Get() {
														if state.StreamTyping.Get() {
															return "正在聆听 · 流式实时上屏"
														}
														return "正在聆听..."
													}
													return "收尾识别中..."
												}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.TextColor(hudTextMute), s.SingleLine(true)))
											})

										ui.Dynamic(func() {
											if state.PendingConfirm.Get() {
												ui.Row().
													Style(s.Of(s.Gap(8), s.Align(s.Center))).
													Children(func() {
														ui.Box().
															Style(s.Of(
																s.PaddingX(10),
																s.PaddingY(4),
																s.Radius(8),
																s.Background(hudBtnBg),
																s.BorderWidth(1),
																s.BorderColor(waveCyan),
															)).
															OnClick(func() {
																if state.OnConfirmPending != nil {
																	state.OnConfirmPending()
																}
															}).
															Children(func() {
																ui.Text("确认提交").Style(s.Of(s.FontSize(11), s.FontWeight(s.Bold), s.TextColor(hudTextMain)))
															})

														ui.Box().
															Style(s.Of(
																s.PaddingX(10),
																s.PaddingY(4),
																s.Radius(8),
																s.Background(hudBtnMuted),
																s.BorderWidth(1),
																s.BorderColor(hudBorder),
															)).
															OnClick(func() {
																if state.OnDismissPending != nil {
																	state.OnDismissPending()
																}
															}).
															Children(func() {
																ui.Text("丢弃").Style(s.Of(s.FontSize(11), s.TextColor(hudTextMute)))
															})
													})
												return
											}

											prov := state.ProviderLabel.Get()
											streaming := state.StreamTyping.Get()
											if prov == "" && !streaming {
												return
											}
											badgeTxt := prov
											if streaming {
												if badgeTxt != "" {
													badgeTxt += " · STREAM"
												} else {
													badgeTxt = "STREAM DIFF"
												}
											}
											ui.Box().
												Style(s.Of(
													s.PaddingX(8),
													s.PaddingY(3),
													s.Radius(8),
													s.Background(hudPillBg),
													s.BorderWidth(1),
													s.BorderColor(hudBorder),
												)).
												Children(func() {
													ui.Text(badgeTxt).Style(s.Of(s.FontSize(10), s.FontWeight(s.Bold), s.TextColor(waveCyan), s.SingleLine(true)))
												})
										})
									})

								ui.Dynamic(func() {
									if state.PendingConfirm.Get() {
										txt := state.Text.Get()
										if txt == "" {
											txt = "等待确认提交"
										}
										ui.Text(FormatStreamingPreview(txt, false, false, 48)).
											Style(s.Of(s.FontSize(13.5), s.TextColor(hudTextMain)))
										return
									}
									var line string
									col := hudTextMain
									if errStr := state.Err.Get(); errStr != "" {
										line = errStr
										col = hudErrColor
									} else {
										rec := state.Recording.Get()
										st := state.StreamTyping.Get()
										if txt := state.Text.Get(); txt != "" {
											line = FormatStreamingPreview(txt, rec, st, HudStreamWindowRune)
										} else if rec {
											line = "请开始说话..."
										} else {
											line = "等待语音输入"
										}
									}
									ui.Text(line).Style(s.Of(s.FontSize(16), s.TextColor(col), s.SingleLine(true)))
								})
							})
					})
			})
	}
}
