package ui

import (
	"fmt"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/controller"
)

const (
	PickWidth        = 520
	PickHeaderHeight = 44
	PickRowHeight    = 58
	PickFooterHeight = 36
	PickCornerRadius = 16
)

var (
	pickBgColor  = s.Hex("#141722")
	pickRowBg    = s.Hex("#1c2030")
	pickRowSelBg = s.Hex("#272f4a")
	pickBorder   = s.Hex("#2e354d")
	pickBadgeBg  = s.Hex("#2e3a59")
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
	return PickHeaderHeight + rowCount*PickRowHeight + PickFooterHeight + 24
}

// PickWindowOptions returns window options for the 520px floating candidate picker.
func PickWindowOptions(rowCount int) mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:         "VoiceKey 候选选择",
		Width:         PickWidth,
		Height:        ComputePickHeight(rowCount),
		Panel:         true,
		Frameless:     true,
		Transparent:   true,
		AlwaysOnTop:   true,
		SkipTaskbar:   true,
		DisableResize: true,
		CornerRadius:  PickCornerRadius,
		Hidden:        true,
	}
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

// PickView renders the multi-channel candidate picker with 1-9/Up/Down/Enter/Esc
// keyboard bindings and a Jev status badge.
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
				s.Padding(12),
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
									return "多通道实时候选中..."
								}
								return "选择识别结果"
							}).Style(s.Of(s.FontSize(14), s.FontWeight(s.Bold), s.TextColor(hudTextMain)))

							ui.Box().
								Style(s.Of(s.PaddingX(8), s.PaddingY(3), s.Radius(10), s.Background(pickBadgeBg))).
								Children(func() {
									ui.Text(func() string {
										switch state.Jev.Get() {
										case controller.JevBusy:
											return "Jev 择优中..."
										case controller.JevFailed:
											return "Jev 已跳过"
										default:
											return "1-9 快选"
										}
									}).Style(s.Of(s.FontSize(11), s.TextColor(waveCyan)))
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
										ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(2))).Children(func() {
											ui.Row().
												Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).
												Children(func() {
													label := fmt.Sprintf("%d. %s", idx+1, rowData.Name)
													ui.Text(label).Style(s.Of(s.FontSize(11), s.FontWeight(s.Bold), s.TextColor(hudTextMute)))
													status := rowData.State.String()
													if rowData.LatencyMS > 0 {
														status = fmt.Sprintf("%s · %dms", status, rowData.LatencyMS)
													}
													ui.Text(status).Style(s.Of(s.FontSize(10), s.TextColor(waveCyan)))
												})
											body := rowData.Text
											if rowData.Err != "" {
												body = rowData.Err
											} else if body == "" {
												body = "等待返回..."
											}
											ui.Text(body).Style(s.Of(s.FontSize(13), s.TextColor(hudTextMain), s.SingleLine(true)))
										})
									})
							}
						})
					})

					// Footer hint.
					ui.Row().
						Style(s.Of(s.Width(s.Fill), s.Height(PickFooterHeight-12), s.Justify(s.SpaceBetween), s.Align(s.Center))).
						Children(func() {
							ui.Text("↑/↓ 切换 · Enter 或 1-9 上屏 · Esc 取消").Style(s.Of(s.FontSize(11), s.TextColor(hudTextMute)))
						})
				})
			})
	}
}
