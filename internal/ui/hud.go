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
	HudWidth        = 680
	HudHeight       = 120
	HudCornerRadius = 23
)

var (
	waveCyan     = s.Hex("#22c3ff")
	waveViolet   = s.Hex("#7b5cff")
	waveMagenta  = s.Hex("#ff3d8b")
	hudBgColor   = s.Hex("#11131a")
	hudBorder    = s.Hex("#2b3042")
	hudTextMain  = s.Hex("#f4f6fb")
	hudTextMute  = s.Hex("#98a2b3")
	hudErrColor  = s.Hex("#ff5c72")
	hudWarnColor = s.Hex("#ffb547")
	hudBtnBg     = s.Hex("#273252")
	hudBtnMuted  = s.Hex("#1d2130")
)

// HudState holds reactive signals driving the floating HUD pill.
type HudState struct {
	Recording        *ui.Signal[bool]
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
	st.PendingConfirm.Set(snap.PendingConfirm)
	st.Level.Set(snap.Level)
	if snap.Text != "" || !snap.Recording {
		st.Text.Set(snap.Text)
	}
	st.Err.Set(snap.Err)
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
// (#22c3ff -> #7b5cff -> #ff3d8b), live streaming transcript preview, and
// non-activating click/keyboard confirmation controls when focus changed mid-stream.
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
				s.Padding(16),
				s.Background(hudBgColor),
				s.Radius(HudCornerRadius),
				s.BorderWidth(1),
				s.BorderColor(hudBorder),
			)).
			Children(func() {
				ui.Row().
					Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(16), s.Align(s.Center))).
					Children(func() {
						// Left: 60fps 3-wave gradient visualizer (uses Peek ONLY inside Draw).
						ui.Box().
							Style(s.Of(s.Width(180), s.Height(64))).
							Draw(func(p *ui.Painter, r ui.Rect) {
								recording := state.Recording.Peek()
								level := state.Level.Peek()
								phase := state.Phase.Peek()
								errText := state.Err.Peek()

								p.AnimationFrameRate(60)
								if recording {
									state.Phase.Set(phase + 0.14)
									p.RepaintAfter(16 * time.Millisecond)
								}

								ampBase := float32(6.0)
								if recording {
									ampBase = 8.0 + level*22.0
								} else if errText != "" {
									ampBase = 3.0
								}

								cy := r.Y + r.H*0.5
								for w := range 3 {
									var path ui.Path
									freq := 0.045 + float64(w)*0.015
									phaseOff := phase + float64(w)*1.45
									amp := ampBase * (1.0 - float32(w)*0.22)
									steps := 36
									for i := 0; i <= steps; i++ {
										t := float32(i) / float32(steps)
										x := r.X + t*r.W
										env := float32(math.Sin(float64(t) * math.Pi))
										y := cy + float32(math.Sin(float64(x)*freq+phaseOff))*amp*env
										if i == 0 {
											path.MoveTo(x, y)
										} else {
											path.LineTo(x, y)
										}
									}
									strokeW := float32(3.0 - float32(w)*0.6)
									p.StrokePathGradient(&path, strokeW, grad)
								}
							})

						// Right: live streaming transcript preview + status/error badge + pending actions.
						ui.Column().
							Style(s.Of(s.Grow(1), s.Gap(6))).
							Children(func() {
								ui.Row().
									Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).
									Children(func() {
										ui.Row().
											Style(s.Of(s.Gap(8), s.Align(s.Center))).
											Children(func() {
												ui.Text(func() string {
													if state.PendingConfirm.Get() {
														if errStr := state.Err.Get(); errStr != "" {
															return errStr
														}
														return controller.FocusChangedWarning
													}
													if state.Err.Get() != "" {
														return "识别异常"
													}
													if state.Recording.Get() {
														return "正在聆听..."
													}
													return "识别中"
												}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.TextColor(hudTextMute), s.SingleLine(true)))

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
											})

										ui.Dynamic(func() {
											if !state.PendingConfirm.Get() {
												return
											}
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
										})
									})

								ui.Text(func() string {
									if state.PendingConfirm.Get() {
										if txt := state.Text.Get(); txt != "" {
											return txt
										}
									}
									if errStr := state.Err.Get(); errStr != "" {
										return errStr
									}
									if txt := state.Text.Get(); txt != "" {
										return txt
									}
									if state.Recording.Get() {
										return "请开始说话..."
									}
									return "等待语音输入"
								}).Style(s.Of(s.FontSize(16), s.TextColor(hudTextMain), s.SingleLine(true)))
							})
					})
			})
	}
}
