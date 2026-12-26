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
	HudWidth            = 540
	HudHeight           = 88
	HudCornerRadius     = 20
	HudStreamWindowRune = 22
)

var (
	waveCyan       = s.Hex("#38bdf8")
	waveViolet     = s.Hex("#6366f1")
	waveMagenta    = s.Hex("#ec4899")
	hudBgColor     = s.Hex("#11131a")
	hudWaveWellBg  = s.Hex("#171b26")
	hudBorder      = s.Hex("#282e40")
	hudTextMain    = s.Hex("#f4f6fb")
	hudTextMute    = s.Hex("#a3adc2")
	hudErrColor    = s.Hex("#f87171")
	hudWarnColor   = s.Hex("#fbbf24")
	hudAccentBg    = s.Hex("#4f46e5")
	hudAccentHover = s.Hex("#4338ca")
	hudBtnMuted    = s.Hex("#1e2333")
	hudBtnHover    = s.Hex("#282f45")
	hudBtnTextMute = s.Hex("#d1d5db")
	hudPillBg      = s.Hex("#1b2030")
	hudPillText    = s.Hex("#93c5fd")
)

type overlayPalette struct {
	Bg          s.Color
	WaveWellBg  s.Color
	WaveRefLine s.Color
	Border      s.Color
	TextMain    s.Color
	TextMute    s.Color
	BtnMuted    s.Color
	BtnHover    s.Color
	BtnTextMute s.Color
	PillBg      s.Color
	PillText    s.Color
	GripDot     s.Color
}

var (
	overlayDarkPalette = overlayPalette{
		Bg:          hudBgColor,
		WaveWellBg:  hudWaveWellBg,
		WaveRefLine: s.Hex("#252a3a"),
		Border:      hudBorder,
		TextMain:    hudTextMain,
		TextMute:    hudTextMute,
		BtnMuted:    hudBtnMuted,
		BtnHover:    hudBtnHover,
		BtnTextMute: hudBtnTextMute,
		PillBg:      hudPillBg,
		PillText:    hudPillText,
		GripDot:     s.Hex("#5b6475"),
	}
	overlayLightPalette = overlayPalette{
		Bg:          s.Hex("#f8fafc"),
		WaveWellBg:  s.Hex("#eef2f7"),
		WaveRefLine: s.Hex("#cbd5e1"),
		Border:      s.Hex("#cbd5e1"),
		TextMain:    s.Hex("#0f172a"),
		TextMute:    s.Hex("#475569"),
		BtnMuted:    s.Hex("#e2e8f0"),
		BtnHover:    s.Hex("#cbd5e1"),
		BtnTextMute: s.Hex("#334155"),
		PillBg:      s.Hex("#e0e7ff"),
		PillText:    s.Hex("#3730a3"),
		GripDot:     s.Hex("#94a3b8"),
	}
	overlaySystemPalette = overlayPalette{
		Bg:          s.LightDark(overlayLightPalette.Bg, overlayDarkPalette.Bg),
		WaveWellBg:  s.LightDark(overlayLightPalette.WaveWellBg, overlayDarkPalette.WaveWellBg),
		WaveRefLine: s.LightDark(overlayLightPalette.WaveRefLine, overlayDarkPalette.WaveRefLine),
		Border:      s.LightDark(overlayLightPalette.Border, overlayDarkPalette.Border),
		TextMain:    s.LightDark(overlayLightPalette.TextMain, overlayDarkPalette.TextMain),
		TextMute:    s.LightDark(overlayLightPalette.TextMute, overlayDarkPalette.TextMute),
		BtnMuted:    s.LightDark(overlayLightPalette.BtnMuted, overlayDarkPalette.BtnMuted),
		BtnHover:    s.LightDark(overlayLightPalette.BtnHover, overlayDarkPalette.BtnHover),
		BtnTextMute: s.LightDark(overlayLightPalette.BtnTextMute, overlayDarkPalette.BtnTextMute),
		PillBg:      s.LightDark(overlayLightPalette.PillBg, overlayDarkPalette.PillBg),
		PillText:    s.LightDark(overlayLightPalette.PillText, overlayDarkPalette.PillText),
		GripDot:     s.LightDark(overlayLightPalette.GripDot, overlayDarkPalette.GripDot),
	}
)

func overlayPaletteForTheme(theme string) overlayPalette {
	switch theme {
	case "light":
		return overlayLightPalette
	case "dark":
		return overlayDarkPalette
	default:
		return overlaySystemPalette
	}
}

// HudState holds reactive signals driving the floating HUD pill.
type HudState struct {
	Recording        *ui.Signal[bool]
	Processing       *ui.Signal[bool]
	StreamTyping     *ui.Signal[bool]
	ProviderLabel    *ui.Signal[string]
	PendingConfirm   *ui.Signal[bool]
	Level            *ui.Signal[float32]
	Text             *ui.Signal[string]
	Err              *ui.Signal[string]
	Mode             *ui.Signal[string]
	Phase            *ui.Signal[float64]
	Theme            *ui.Signal[string]
	OnConfirmPending func()
	OnDismissPending func()
	OnCancel         func()
}

// NewHudState initializes HUD signals with idle defaults.
func NewHudState() *HudState {
	return &HudState{
		Recording:      ui.NewSignal(false),
		Processing:     ui.NewSignal(false),
		StreamTyping:   ui.NewSignal(false),
		ProviderLabel:  ui.NewSignal(""),
		PendingConfirm: ui.NewSignal(false),
		Level:          ui.NewSignal[float32](0),
		Text:           ui.NewSignal(""),
		Err:            ui.NewSignal(""),
		Mode:           ui.NewSignal("idle"),
		Phase:          ui.NewSignal[float64](0),
		Theme:          ui.NewSignal("system"),
	}
}

// Apply updates HudState from a controller snapshot.
func (st *HudState) Apply(snap controller.HudSnapshot) {
	st.Mode.Set(snap.Mode.String())
	st.Recording.Set(snap.Recording)
	if st.Processing != nil {
		st.Processing.Set(snap.Processing)
	}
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

// PositionHudWindow places the compact 540x88 HUD pill near the bottom-center of the active display's work area.
func PositionHudWindow(w *mygo.Window) {
	PositionHudWindowNear(w, nil)
}

// PositionHudWindowNear anchors the HUD centered on anchor (e.g. FloatPill's
// current bounds) and clamps it cleanly inside that display's work area,
// falling back to bottom-center when anchor is nil.
func PositionHudWindowNear(w *mygo.Window, anchor *mygo.Rectangle) {
	if w == nil {
		return
	}
	var d mygo.Display
	if anchor != nil && anchor.Width > 0 && anchor.Height > 0 {
		d = displayNearestOrActive(mygo.Point{X: anchor.X + anchor.Width/2, Y: anchor.Y + anchor.Height/2})
	} else {
		d = activeDisplay()
	}
	wa := d.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		return
	}
	x := wa.X + (wa.Width-HudWidth)/2
	y := wa.Y + wa.Height - HudHeight - 28
	if anchor != nil && anchor.Width > 0 && anchor.Height > 0 {
		x = anchor.X + (anchor.Width-HudWidth)/2
		y = anchor.Y + (anchor.Height-HudHeight)/2
	}
	x, y = clampRectToWorkArea(x, y, HudWidth, HudHeight, wa, 8)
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

// HudView renders the compact 540x88 pill with a custom 60fps 3-wave gradient Painter,
// live streaming transcript preview with tail-windowing, engine/mode pill badge,
// and non-activating click/keyboard confirmation controls on focus change.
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
				return
			}
			if (state.Recording.Peek() || (state.Processing != nil && state.Processing.Peek())) && state.OnCancel != nil {
				state.OnCancel()
			}
		})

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
				s.PaddingX(14),
				s.PaddingY(12),
				s.Background(pal.Bg),
				s.Radius(HudCornerRadius),
				s.BorderWidth(1),
				s.BorderColor(pal.Border),
			)).
			Children(func() {
				ui.Row().
					Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(14), s.Align(s.Center))).
					Children(func() {
						// Left: 60fps 3-wave gradient visualizer inside borderless recessed acoustic well (no nested card border).
						ui.Box().
							Style(s.Of(
								s.Width(124),
								s.Height(54),
								s.NoShrink(true),
								s.Radius(12),
								s.Background(pal.WaveWellBg),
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

								padX := float32(8.0)
								innerW := r.W - padX*2
								if innerW <= 8 {
									return
								}
								cy := r.Y + r.H*0.5

								// Subtle center reference line
								p.Fill(ui.Rect{X: r.X + padX, Y: cy - 0.5, W: innerW, H: 1}, pal.WaveRefLine, 0)

								ampBase := float32(4.2)
								if recording {
									ampBase = 5.5 + level*15.5
								} else if pending {
									ampBase = 3.5
								} else if errText != "" {
									ampBase = 2.5
								}

								for w := range 3 {
									var path ui.Path
									freq := 0.062 + float64(w)*0.020
									phaseOff := phase + float64(w)*1.45
									amp := ampBase * (1.0 - float32(w)*0.22)
									steps := 36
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
									strokeW := float32(2.4 - float32(w)*0.45)
									p.StrokePathGradient(&path, strokeW, grad)
								}
							})

						// Right: live streaming transcript preview + status/engine badges + pending actions.
						ui.Column().
							Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(5))).
							Children(func() {
								ui.Row().
									Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).
									Children(func() {
										ui.Row().
											Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(7), s.Align(s.Center), s.Overflow(s.ClipX))).
											Children(func() {
												ui.Box().
													Style(s.Of(s.Width(8), s.Height(8), s.NoShrink(true), s.Radius(4))).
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
														return "识别提示 · 请重试"
													}
													if state.Recording.Get() {
														if state.StreamTyping.Get() {
															return "正在聆听 · 流式实时上屏"
														}
														return "正在聆听..."
													}
													return "收尾识别中..."
												}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(pal.TextMute), s.SingleLine(true)))
											})

										ui.Dynamic(func() {
											if state.PendingConfirm.Get() {
												ui.Row().
													Style(s.Of(s.NoShrink(true), s.Gap(6), s.Align(s.Center))).
													Children(func() {
														ui.Box().
															Style(s.Of(
																s.PaddingX(10),
																s.PaddingY(4),
																s.Radius(8),
																s.Background(hudAccentBg),
																s.Cursor(s.CursorPointer),
																s.Hover(s.Background(hudAccentHover)),
															)).
															OnClick(func() {
																if state.OnConfirmPending != nil {
																	state.OnConfirmPending()
																}
															}).
															Children(func() {
																ui.Text("确认提交").Style(s.Of(s.FontSize(11.5), s.FontWeight(s.Semibold), s.TextColor(hudTextMain), s.SingleLine(true)))
															})

														ui.Box().
															Style(s.Of(
																s.PaddingX(10),
																s.PaddingY(4),
																s.Radius(8),
																s.Background(pal.BtnMuted),
																s.BorderWidth(1),
																s.BorderColor(pal.Border),
																s.Cursor(s.CursorPointer),
																s.Hover(s.Background(pal.BtnHover)),
															)).
															OnClick(func() {
																if state.OnDismissPending != nil {
																	state.OnDismissPending()
																}
															}).
															Children(func() {
																ui.Text("丢弃").Style(s.Of(s.FontSize(11.5), s.TextColor(pal.BtnTextMute), s.SingleLine(true)))
															})
													})
												return
											}

											prov := state.ProviderLabel.Get()
											streaming := state.StreamTyping.Get()
											canAbort := state.Recording.Get() || (state.Processing != nil && state.Processing.Get())
											if prov == "" && !streaming && !canAbort {
												return
											}
											ui.Row().Style(s.Of(s.NoShrink(true), s.Gap(6), s.Align(s.Center))).Children(func() {
												if prov != "" || streaming {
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
															s.NoShrink(true),
															s.PaddingX(8),
															s.PaddingY(3),
															s.Radius(8),
															s.Background(pal.PillBg),
														)).
														Children(func() {
															ui.Text(badgeTxt).Style(s.Of(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(pal.PillText), s.SingleLine(true)))
														})
												}
												if canAbort && state.OnCancel != nil {
													ui.Box().
														Style(s.Of(
															s.Width(22),
															s.Height(22),
															s.NoShrink(true),
															s.Radius(11),
															s.Background(pal.BtnMuted),
															s.Cursor(s.CursorPointer),
															s.Hover(s.Background(pal.BtnHover)),
														)).
														OnClick(func() {
															state.OnCancel()
														}).
														Children(func() {
															ui.Row().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center))).Children(func() {
																ui.Text("×").Style(s.Of(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(pal.BtnTextMute), s.SingleLine(true)))
															})
														})
												}
											})
										})
									})

								ui.Dynamic(func() {
									if state.PendingConfirm.Get() {
										txt := state.Text.Get()
										if txt == "" {
											txt = "等待确认提交"
										}
										ui.Text(FormatStreamingPreview(txt, false, false, 46)).
											Style(s.Of(s.FontSize(13), s.LineHeight(1.35), s.MaxLines(2), s.TextColor(pal.TextMain)))
										return
									}
									var line string
									col := pal.TextMain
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
									ui.Text(line).Style(s.Of(s.FontSize(14.5), s.TextColor(col), s.SingleLine(true)))
								})
							})
					})
			})
		})
	}
}
