package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/platform"
)

const (
	PickWidth        = 496
	PickHeaderHeight = 40
	PickRowHeight    = 78
	PickFooterHeight = 28
	PickCornerRadius = 16
	PickMaxHeight    = 480
)

var (
	pickBgColor     = s.Hex("#131620")
	pickRowBg       = s.Hex("#1a1e2c")
	pickRowHoverBg  = s.Hex("#212638")
	pickRowSelBg    = s.Hex("#202642")
	pickBorder      = s.Hex("#282e40")
	pickSelBorder   = s.Hex("#6366f1")
	pickBadgeBg     = s.Hex("#1c2438")
	pickBadgeText   = s.Hex("#93c5fd")
	pickSelPill     = s.Hex("#3730a3")
	pickSelPillText = s.Hex("#eef2ff")
	pickDoneColor   = s.Hex("#34d399")
	pickStreamColor = s.Hex("#818cf8")
)

// PickState holds reactive signals for the multi-channel candidate picker.
type PickState struct {
	Recording *ui.Signal[bool]
	AutoStop  *ui.Signal[bool]
	Level     *ui.Signal[float32]
	Phase     *ui.Signal[float64]
	HoldLabel *ui.Signal[string]
	TapLabel  *ui.Signal[string]
	Rows      *ui.Signal[[]controller.CandidateRow]
	Selected  *ui.Signal[int]
	Jev       *ui.Signal[controller.JevState]
}

// NewPickState initializes PickState signals.
func NewPickState() *PickState {
	return &PickState{
		Recording: ui.NewSignal(false),
		AutoStop:  ui.NewSignal(false),
		Level:     ui.NewSignal[float32](0),
		Phase:     ui.NewSignal[float64](0),
		HoldLabel: ui.NewSignal("右 Alt"),
		TapLabel:  ui.NewSignal("右 Ctrl"),
		Rows: ui.NewSignalFunc([]controller.CandidateRow(nil), func(a, b []controller.CandidateRow) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i] != b[i] {
					return false
				}
			}
			return true
		}),
		Selected: ui.NewSignal(0),
		Jev:      ui.NewSignal(controller.JevIdle),
	}
}

// Apply updates PickState from a controller snapshot.
func (st *PickState) Apply(snap controller.PickSnapshot) {
	st.Recording.Set(snap.Recording)
	st.AutoStop.Set(snap.AutoStop)
	st.Level.Set(snap.Level)
	if strings.TrimSpace(snap.HoldKeyLabel) != "" {
		st.HoldLabel.Set(snap.HoldKeyLabel)
	}
	if strings.TrimSpace(snap.TapKeyLabel) != "" {
		st.TapLabel.Set(snap.TapKeyLabel)
	}
	cp := make([]controller.CandidateRow, len(snap.Rows))
	copy(cp, snap.Rows)
	st.Rows.Set(cp)
	st.Selected.Set(snap.Selected)
	st.Jev.Set(snap.Jev)
}

func pickRowSlotHeight(rowCount int) int {
	switch {
	case rowCount <= 2:
		return 86
	case rowCount == 3:
		return 80
	default:
		return PickRowHeight
	}
}

func pickMaxRunesForRows(rowCount int) int {
	switch {
	case rowCount <= 2:
		return 72
	case rowCount == 3:
		return 58
	default:
		return 50
	}
}

// formatPickStreamingBody preserves multi-line streaming text (keeping the newest tail only when
// exceeding 2 full lines so active speech never freezes) and appends a live cursor.
func formatPickStreamingBody(text string, live bool, maxRunes int) string {
	if text == "" {
		return ""
	}
	if maxRunes < 32 {
		maxRunes = 56
	}
	runes := []rune(text)
	out := text
	if len(runes) > maxRunes {
		out = "…" + string(runes[len(runes)-(maxRunes-1):])
	}
	if live {
		out += " ▍"
	}
	return out
}

// ComputePickHeight returns the exact window height for rowCount candidate rows,
// capped at PickMaxHeight so 6-9 channels scroll cleanly without clipping off-screen.
func ComputePickHeight(rowCount int) int {
	if rowCount < 1 {
		rowCount = 1
	}
	// Outer padding (12*2=24) + header (32) + footer (20) + 2 column gaps (8*2=16) + row list height.
	h := 92 + rowCount*pickRowSlotHeight(rowCount)
	if h > PickMaxHeight {
		return PickMaxHeight
	}
	return h
}

// PickWindowOptions returns window options for the compact 496px floating candidate picker.
// DisableFocus ensures showing or clicking Pick never steals keyboard focus from the user's editor.
func PickWindowOptions(rowCount int) mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:         "VoiceKey 候选选择",
		Width:         PickWidth,
		Height:        ComputePickHeight(rowCount),
		Panel:         true,
		DisableFocus:  true,
		Frameless:     true,
		Transparent:   true,
		AlwaysOnTop:   true,
		SkipTaskbar:   true,
		DisableResize: true,
		CornerRadius:  PickCornerRadius,
		Hidden:        true,
	}
}

func clampInt(v, minV, maxV int) int {
	if maxV < minV {
		return minV
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// PositionPickWindow anchors the Pick candidate panel near the focused text caret (or
// bottom-center of the active display's work area when no caret rect is reported),
// clamping strictly inside the display's usable work area.
func PositionPickWindow(w *mygo.Window, caret platform.CaretRect, hasCaret bool, rowCount int) {
	if w == nil {
		return
	}
	h := ComputePickHeight(rowCount)
	d := activeDisplay()
	wa := d.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		ResizePickWindow(w, 120, 120, rowCount)
		return
	}
	if h > wa.Height-16 {
		h = max(wa.Height-16, 120)
	}
	const gap = 8
	x := wa.X + (wa.Width-PickWidth)/2
	y := wa.Y + wa.Height - h - 72

	if hasCaret {
		scale := 1.0
		if caret.Physical && d.ScaleFactor > 1.0 {
			scale = d.ScaleFactor
		}
		cx := int(math.Round(caret.X / scale))
		cy := int(math.Round(caret.Y / scale))
		ch := int(math.Round(caret.H / scale))
		if cx >= wa.X && cx <= wa.X+wa.Width && cy >= wa.Y && cy <= wa.Y+wa.Height {
			x = cx - 40
			if cy-h-gap >= wa.Y+gap {
				y = cy - h - gap
			} else {
				y = cy + ch + gap
			}
		}
	}

	x = clampInt(x, wa.X+gap, wa.X+wa.Width-PickWidth-gap)
	y = clampInt(y, wa.Y+gap, wa.Y+wa.Height-h-gap)
	w.SetBounds(mygo.Rectangle{
		X:      x,
		Y:      y,
		Width:  PickWidth,
		Height: h,
	})
}

// ResizePickWindow updates the picker window bounds to fit rowCount rows cleanly.
func ResizePickWindow(w *mygo.Window, x, y, rowCount int) {
	if w == nil {
		return
	}
	w.SetBounds(mygo.Rectangle{
		X:      x,
		Y:      y,
		Width:  PickWidth,
		Height: ComputePickHeight(rowCount),
	})
}

func formatRowStatusLabel(st controller.RowState, latencyMS uint64) (string, s.Color) {
	switch st {
	case controller.RowListen:
		if latencyMS > 0 {
			return fmt.Sprintf("流式输出中 · 首字 %dms", latencyMS), pickStreamColor
		}
		return "流式输出中", pickStreamColor
	case controller.RowWait:
		return "收尾确认中…", hudWarnColor
	case controller.RowFinal:
		if latencyMS > 0 {
			return fmt.Sprintf("已完成 · %dms", latencyMS), pickDoneColor
		}
		return "已完成", pickDoneColor
	case controller.RowError:
		return "未识别 / 异常", hudErrColor
	default:
		return "已跳过", hudTextMute
	}
}

// PickView renders the multi-channel candidate picker with a live animated voice waveform header,
// multi-line wrapped streaming rows with live ▍ cursor, 1:1 VoiceKey keyboard bindings (1-9 select/confirm,
// Tab/Up/Down cycle, Enter commit, hotkey continuation, Esc cancel), and a Jev arbitration status badge.
func PickView(state *PickState, onChoose func(idx int), onCancel func()) func() {
	grad := ui.LinearGradient{
		Angle: 90,
		Stops: []ui.GradientStop{
			{Color: waveCyan, At: 0.0},
			{Color: waveViolet, At: 0.5},
			{Color: waveMagenta, At: 1.0},
		},
	}

	return func() {
		ui.Shortcut(0, ui.KeyUp, func() {
			rows := state.Rows.Peek()
			if len(rows) == 0 {
				return
			}
			cur := state.Selected.Peek()
			state.Selected.Set((cur + len(rows) - 1) % len(rows))
		})
		cycleNext := func() {
			rows := state.Rows.Peek()
			if len(rows) == 0 {
				return
			}
			cur := state.Selected.Peek()
			state.Selected.Set((cur + 1) % len(rows))
		}
		ui.Shortcut(0, ui.KeyDown, cycleNext)
		ui.Shortcut(0, ui.KeyTab, cycleNext)
		ui.Shortcut(0, ui.KeyEnter, func() {
			if onChoose != nil {
				onChoose(state.Selected.Peek())
			}
		})
		ui.Shortcut(0, ui.KeyEscape, func() {
			if onCancel != nil {
				onCancel()
			}
		})
		digits := []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
		for i, k := range digits {
			idx := i
			ui.Shortcut(0, k, func() {
				if idx >= len(state.Rows.Peek()) {
					return
				}
				if state.Selected.Peek() == idx {
					if onChoose != nil {
						onChoose(idx)
					}
				} else {
					state.Selected.Set(idx)
				}
			})
		}

		ui.Box().
			Style(s.Of(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Padding(12),
				s.Background(pickBgColor),
				s.Radius(PickCornerRadius),
				s.BorderWidth(1),
				s.BorderColor(pickBorder),
			)).
			Children(func() {
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8))).Children(func() {
					// Header row: Live voice waveform + recording/completion state + Jev badge.
					ui.Row().
						Style(s.Of(s.Width(s.Fill), s.Height(32), s.NoShrink(true), s.Align(s.Center), s.Justify(s.SpaceBetween))).
						Children(func() {
							ui.Row().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(10), s.Align(s.Center))).Children(func() {
								// Live 3-wave voice visualizer well (borderless recessed surface, avoids nested card).
								ui.Box().
									Style(s.Of(
										s.Width(96),
										s.Height(26),
										s.NoShrink(true),
										s.Radius(8),
										s.Background(hudWaveWellBg),
									)).
									Draw(func(p *ui.Painter, r ui.Rect) {
										rec := state.Recording.Peek()
										lvl := state.Level.Peek()
										ph := state.Phase.Peek()
										p.AnimationFrameRate(60)
										if rec {
											state.Phase.Set(ph + 0.16)
											p.RepaintAfter(16 * time.Millisecond)
										}
										padX := float32(7.0)
										innerW := r.W - padX*2
										if innerW <= 6 {
											return
										}
										cy := r.Y + r.H*0.5
										p.Fill(ui.Rect{X: r.X + padX, Y: cy - 0.5, W: innerW, H: 1}, s.Hex("#262d42"), 0)
										ampBase := float32(2.0)
										if rec {
											ampBase = 3.0 + lvl*7.5
										}
										for w := range 3 {
											var path ui.Path
											freq := 0.075 + float64(w)*0.022
											phaseOff := ph + float64(w)*1.4
											amp := ampBase * (1.0 - float32(w)*0.22)
											const steps = 26
											for step := 0; step <= steps; step++ {
												t := float32(step) / float32(steps)
												x := r.X + padX + t*innerW
												env := float32(math.Sin(float64(t) * math.Pi))
												y := cy + float32(math.Sin(float64(x)*freq+phaseOff))*amp*env
												if step == 0 {
													path.MoveTo(x, y)
												} else {
													path.LineTo(x, y)
												}
											}
											p.StrokePathGradient(&path, float32(1.9-float32(w)*0.35), grad)
										}
									})

								ui.Text(func() string {
									if state.Recording.Get() {
										if state.AutoStop.Get() {
											return fmt.Sprintf("聆听中 · 再按 %s 结束", state.TapLabel.Get())
										}
										return fmt.Sprintf("聆听中 · 松开 %s 结束", state.HoldLabel.Get())
									}
									rows := state.Rows.Get()
									waiting := 0
									done := 0
									for _, r := range rows {
										if r.State == controller.RowListen || r.State == controller.RowWait {
											waiting++
										} else if r.State == controller.RowFinal {
											done++
										}
									}
									if waiting > 0 && len(rows) > 0 {
										return fmt.Sprintf("定稿确认中 %d/%d", done, len(rows))
									}
									return "全部完成 · 可续说或上屏"
								}).Style(s.Of(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(hudTextMain), s.SingleLine(true)))
							})

							ui.Row().Style(s.Of(s.NoShrink(true), s.Gap(6), s.Align(s.Center))).Children(func() {
								ui.Box().
									Style(s.Of(s.NoShrink(true), s.PaddingX(9), s.PaddingY(4), s.Radius(8), s.Background(pickBadgeBg))).
									Children(func() {
										ui.Text(func() string {
											switch state.Jev.Get() {
											case controller.JevBusy:
												return "Jev 择优中..."
											case controller.JevFailed:
												return "Jev 已跳过"
											default:
												return "1-9 选行"
											}
										}).Style(s.Of(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(pickBadgeText), s.SingleLine(true)))
									})
								ui.Box().
									Style(s.Of(
										s.Width(24),
										s.Height(24),
										s.NoShrink(true),
										s.Radius(12),
										s.Background(hudBtnMuted),
										s.Cursor(s.CursorPointer),
										s.Hover(s.Background(hudBtnHover)),
									)).
									OnClick(func() {
										if onCancel != nil {
											onCancel()
										}
									}).
									Children(func() {
										ui.Row().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center))).Children(func() {
											ui.Text("×").Style(s.Of(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(hudBtnTextMute), s.SingleLine(true)))
										})
									})
							})
						})

					// Candidate rows (scroll-safe when 6+ channels so nothing clips off-screen).
					renderRows := func() {
						ui.Dynamic(func() {
							rows := state.Rows.Get()
							sel := state.Selected.Get()
							slotH := pickRowSlotHeight(len(rows)) - 6
							maxRunes := pickMaxRunesForRows(len(rows))
							ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(6))).Children(func() {
								if len(rows) == 0 {
									ui.Text("暂无候选结果 · 按 Esc 关闭或再按快捷键续说").Style(s.Of(s.FontSize(12), s.TextColor(hudTextMute)))
									return
								}
								for i, r := range rows {
									idx := i
									rowData := r
									bg := pickRowBg
									borderColor := pickBorder
									hoverBg := pickRowHoverBg
									if idx == sel {
										bg = pickRowSelBg
										borderColor = pickSelBorder
										hoverBg = pickRowSelBg
									}
									statusLabel, statusColor := formatRowStatusLabel(rowData.State, rowData.LatencyMS)
									ui.Box().
										Style(s.Of(
											s.Width(s.Fill),
											s.Height(slotH),
											s.PaddingX(12),
											s.PaddingY(7),
											s.Radius(10),
											s.Background(bg),
											s.BorderWidth(1),
											s.BorderColor(borderColor),
											s.Cursor(s.CursorPointer),
											s.Hover(s.Background(hoverBg)),
										)).
										OnClick(func() {
											state.Selected.Set(idx)
											if onChoose != nil {
												onChoose(idx)
											}
										}).
										Children(func() {
											ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(4))).Children(func() {
												ui.Row().
													Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).
													Children(func() {
														ui.Row().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(6), s.Align(s.Center))).Children(func() {
															label := fmt.Sprintf("%d. %s", idx+1, rowData.Name)
															ui.Text(label).Style(s.Of(s.FontSize(11.5), s.FontWeight(s.Semibold), s.TextColor(hudTextMute), s.SingleLine(true)))
															if idx == sel {
																ui.Box().
																	Style(s.Of(s.NoShrink(true), s.PaddingX(6), s.PaddingY(1), s.Radius(6), s.Background(pickSelPill))).
																	Children(func() {
																		ui.Text("↵ 已选中").Style(s.Of(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(pickSelPillText), s.SingleLine(true)))
																	})
															}
														})
														ui.Text(statusLabel).Style(s.Of(s.NoShrink(true), s.FontSize(11), s.FontWeight(s.Semibold), s.FontFeatures("tnum"), s.TextColor(statusColor), s.SingleLine(true)))
													})
												body := rowData.Text
												bodyColor := hudTextMain
												isLive := rowData.State == controller.RowListen || rowData.State == controller.RowWait
												if rowData.Err != "" {
													body = "识别失败：" + rowData.Err
													bodyColor = hudErrColor
												} else if body == "" {
													if rowData.State == controller.RowListen {
														body = "正在接收 16kHz/20ms 实时流式语音帧..."
													} else {
														body = "等待云端返回..."
													}
													bodyColor = hudTextMute
												} else {
													body = formatPickStreamingBody(body, isLive, maxRunes)
												}
												ui.Text(body).Style(s.Of(s.FontSize(13), s.LineHeight(1.38), s.MaxLines(2), s.TextColor(bodyColor)))
											})
										})
								}
							})
						})
					}
					ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Grow(1))).Children(renderRows)

					// Footer hint matching 1:1 VoiceKey shortcuts + multi-segment continuation.
					ui.Row().
						Style(s.Of(s.Width(s.Fill), s.Height(20), s.NoShrink(true), s.Justify(s.SpaceBetween), s.Align(s.Center))).
						Children(func() {
							ui.Text(func() string {
								n := len(state.Rows.Get())
								if n < 1 {
									n = 2
								}
								return fmt.Sprintf("1-%d 选行 · Tab/↑↓ 切换 · Enter 上屏 · 再按续说 · Esc 取消", n)
							}).Style(s.Of(s.FontSize(11), s.TextColor(hudTextMute), s.SingleLine(true)))
						})
				})
			})
	}
}
