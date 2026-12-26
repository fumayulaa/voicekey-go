package ui

import (
	"fmt"
	"math"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/platform"
)

const (
	PickWidth        = 520
	PickHeaderHeight = 44
	PickRowHeight    = 60
	PickFooterHeight = 36
	PickCornerRadius = 16
)

var (
	pickBgColor  = s.Hex("#141722")
	pickRowBg    = s.Hex("#1c2030")
	pickRowSelBg = s.Hex("#252d47")
	pickBorder   = s.Hex("#2e354d")
	pickBadgeBg  = s.Hex("#23304d")
	pickSelPill  = s.Hex("#362c66")
)

// PickState holds reactive signals for the multi-channel candidate picker.
type PickState struct {
	Recording *ui.Signal[bool]
	Rows      *ui.Signal[[]controller.CandidateRow]
	Selected  *ui.Signal[int]
	Jev       *ui.Signal[controller.JevState]
}

// NewPickState initializes PickState signals.
func NewPickState() *PickState {
	return &PickState{
		Recording: ui.NewSignal(false),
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
	cp := make([]controller.CandidateRow, len(snap.Rows))
	copy(cp, snap.Rows)
	st.Rows.Set(cp)
	st.Selected.Set(snap.Selected)
	st.Jev.Set(snap.Jev)
}

// ComputePickHeight returns the exact window height for rowCount candidate rows.
func ComputePickHeight(rowCount int) int {
	if rowCount < 1 {
		rowCount = 1
	}
	return PickHeaderHeight + rowCount*PickRowHeight + PickFooterHeight + 26
}

// PickWindowOptions returns window options for the 520px floating candidate picker.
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
		return "流式输出中", waveMagenta
	case controller.RowWait:
		return "收尾确认中…", hudWarnColor
	case controller.RowFinal:
		if latencyMS > 0 {
			return fmt.Sprintf("已完成 · %dms", latencyMS), waveCyan
		}
		return "已完成", waveCyan
	case controller.RowError:
		return "未识别 / 异常", hudErrColor
	default:
		return "已跳过", hudTextMute
	}
}

// PickView renders the multi-channel candidate picker with live streaming partial rows,
// 1-9/Up/Down/Enter/Esc keyboard bindings, and a Jev arbitration status badge.
func PickView(state *PickState, onChoose func(idx int), onCancel func()) func() {
	return func() {
		ui.Shortcut(0, ui.KeyUp, func() {
			rows := state.Rows.Peek()
			if len(rows) == 0 {
				return
			}
			cur := state.Selected.Peek()
			state.Selected.Set((cur + len(rows) - 1) % len(rows))
		})
		ui.Shortcut(0, ui.KeyDown, func() {
			rows := state.Rows.Peek()
			if len(rows) == 0 {
				return
			}
			cur := state.Selected.Peek()
			state.Selected.Set((cur + 1) % len(rows))
		})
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
				if idx < len(state.Rows.Peek()) && onChoose != nil {
					onChoose(idx)
				}
			})
		}

		ui.Box().
			Style(s.Of(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Padding(14),
				s.Background(pickBgColor),
				s.Radius(PickCornerRadius),
				s.BorderWidth(1),
				s.BorderColor(pickBorder),
			)).
			Children(func() {
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
					// Header row + Jev badge.
					ui.Row().
						Style(s.Of(s.Width(s.Fill), s.Height(PickHeaderHeight-12), s.Align(s.Center), s.Justify(s.SpaceBetween))).
						Children(func() {
							ui.Text(func() string {
								if state.Recording.Get() {
									return "多通道并发流式听写中..."
								}
								return "选择最佳识别结果"
							}).Style(s.Of(s.FontSize(14), s.FontWeight(s.Bold), s.TextColor(hudTextMain)))

							ui.Box().
								Style(s.Of(s.PaddingX(10), s.PaddingY(4), s.Radius(10), s.Background(pickBadgeBg))).
								Children(func() {
									ui.Text(func() string {
										switch state.Jev.Get() {
										case controller.JevBusy:
											return "Jev 择优中..."
										case controller.JevFailed:
											return "Jev 已跳过"
										default:
											return "1-9 秒选上屏"
										}
									}).Style(s.Of(s.FontSize(11), s.FontWeight(s.Bold), s.TextColor(waveCyan)))
								})
						})

					// Candidate rows (reactive).
					ui.Dynamic(func() {
						rows := state.Rows.Get()
						sel := state.Selected.Get()
						ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(6))).Children(func() {
							if len(rows) == 0 {
								ui.Text("暂无候选结果").Style(s.Of(s.FontSize(12), s.TextColor(hudTextMute)))
								return
							}
							for i, r := range rows {
								idx := i
								rowData := r
								bg := pickRowBg
								borderColor := pickBorder
								if idx == sel {
									bg = pickRowSelBg
									borderColor = waveViolet
								}
								statusLabel, statusColor := formatRowStatusLabel(rowData.State, rowData.LatencyMS)
								ui.Box().
									Style(s.Of(
										s.Width(s.Fill),
										s.Height(PickRowHeight-6),
										s.PaddingX(12),
										s.PaddingY(8),
										s.Radius(10),
										s.Background(bg),
										s.BorderWidth(1),
										s.BorderColor(borderColor),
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
												Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).
												Children(func() {
													ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
														label := fmt.Sprintf("%d. %s", idx+1, rowData.Name)
														ui.Text(label).Style(s.Of(s.FontSize(11), s.FontWeight(s.Bold), s.TextColor(hudTextMute)))
														if idx == sel {
															ui.Box().
																Style(s.Of(s.PaddingX(6), s.PaddingY(1), s.Radius(6), s.Background(pickSelPill))).
																Children(func() {
																	ui.Text("↵ 候选").Style(s.Of(s.FontSize(9), s.FontWeight(s.Bold), s.TextColor(hudTextMain)))
																})
														}
													})
													ui.Text(statusLabel).Style(s.Of(s.FontSize(10), s.FontWeight(s.Bold), s.TextColor(statusColor)))
												})
											body := rowData.Text
											bodyColor := hudTextMain
											if rowData.Err != "" {
												body = rowData.Err
												bodyColor = hudErrColor
											} else if body == "" {
												if rowData.State == controller.RowListen {
													body = "正在接收 20ms 流式语音帧..."
												} else {
													body = "等待云端返回..."
												}
												bodyColor = hudTextMute
											} else if rowData.State == controller.RowListen {
												body = FormatStreamingPreview(body, true, true, 28)
											} else {
												body = FormatStreamingPreview(body, false, false, 30)
											}
											ui.Text(body).Style(s.Of(s.FontSize(13), s.TextColor(bodyColor), s.SingleLine(true)))
										})
									})
							}
						})
					})

					// Footer hint.
					ui.Row().
						Style(s.Of(s.Width(s.Fill), s.Height(PickFooterHeight-12), s.Justify(s.SpaceBetween), s.Align(s.Center))).
						Children(func() {
							ui.Text("↑/↓ 切换 · Enter 或 1-9 上屏（自动还原目标窗口焦点） · Esc 取消").Style(s.Of(s.FontSize(11), s.TextColor(hudTextMute)))
						})
				})
			})
	}
}
