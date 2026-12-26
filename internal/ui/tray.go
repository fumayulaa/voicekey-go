package ui

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// TrayTranscriptItem represents one clickable recent transcript in the tray submenu.
type TrayTranscriptItem struct {
	Label string
	Text  string
}

// TrayCallbacks handles system tray menu actions.
type TrayCallbacks struct {
	OnSelectChannel      func(id string)
	OnSelectMic          func(deviceID, deviceName string)
	AlwaysShowFloat      bool
	OnToggleFloat        func(show bool)
	OnResetFloatPos      func()
	CanCancel            bool
	OnCancelSession      func()
	LastTranscript       string
	OnCopyLastTranscript func()
	RecentTranscripts    []TrayTranscriptItem
	OnCopyTranscript     func(text string)
	OnOpenRecentFile     func()
	OnClearRecent        func()
	HookMissing          bool
	OnOpenOnboarding     func()
	OnTogglePause        func(paused bool)
	OnReload             func()
	OnOpenLogsDir        func()
	OnOpenSettings       func()
	OnQuit               func()
}

// BuildTrayMenu constructs the tray menu with status line, engine/plugin/group
// radio selector, quick microphone submenu, float/cancel/copy actions, pause toggle,
// reload, settings, and quit.
func BuildTrayMenu(
	statusLine string,
	channels []vktypes.ChannelInfo,
	activeID string,
	mics []audio.DeviceInfo,
	activeMicID string,
	paused bool,
	cb TrayCallbacks,
) *mygo.Menu {
	statusItem := &mygo.MenuItem{Label: statusLine, Disabled: true}
	if cb.HookMissing && cb.OnOpenOnboarding != nil {
		statusItem = &mygo.MenuItem{
			Label: statusLine,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				cb.OnOpenOnboarding()
			},
		}
	}
	items := []*mygo.MenuItem{
		statusItem,
		{Type: mygo.MenuItemSeparator},
	}
	if cb.CanCancel && cb.OnCancelSession != nil {
		items = append(items,
			&mygo.MenuItem{
				Label: "取消当前识别",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					cb.OnCancelSession()
				},
			},
			&mygo.MenuItem{Type: mygo.MenuItemSeparator},
		)
	}
	for _, ch := range channels {
		c := ch
		items = append(items, &mygo.MenuItem{
			Label:   c.Name,
			Type:    mygo.MenuItemRadio,
			Checked: c.ID == activeID,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnSelectChannel != nil {
					cb.OnSelectChannel(c.ID)
				}
			},
		})
	}

	activeMicName, _, activeMicVirtual := resolveActiveMicInfo(mics, activeMicID)
	micTitle := "麦克风：" + activeMicName
	if activeMicID == "" && !strings.Contains(activeMicName, "智能避开") {
		micTitle = "麦克风：系统默认（" + activeMicName + "）"
	}
	if activeMicVirtual {
		micTitle += " ⚠"
	}
	micSub := []*mygo.MenuItem{
		{
			Label:   "系统默认（智能自动避开虚拟静音麦）",
			Type:    mygo.MenuItemRadio,
			Checked: activeMicID == "",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnSelectMic != nil {
					cb.OnSelectMic("", "系统默认麦克风")
				}
			},
		},
		{Type: mygo.MenuItemSeparator},
	}
	for _, m := range mics {
		dev := m
		lbl := dev.Name
		if dev.IsDefault {
			lbl += " [默认]"
		}
		if audio.IsVirtualLoopbackName(dev.Name) {
			lbl += " [⚠ 虚拟线缆]"
		}
		micSub = append(micSub, &mygo.MenuItem{
			Label:   lbl,
			Type:    mygo.MenuItemRadio,
			Checked: activeMicID == dev.ID,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnSelectMic != nil {
					cb.OnSelectMic(dev.ID, dev.Name)
				}
			},
		})
	}

	items = append(items,
		&mygo.MenuItem{Type: mygo.MenuItemSeparator},
		&mygo.MenuItem{
			Label:   micTitle,
			Submenu: micSub,
		},
		&mygo.MenuItem{
			Label:   "常驻悬浮胶囊",
			Type:    mygo.MenuItemCheckbox,
			Checked: cb.AlwaysShowFloat,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnToggleFloat != nil {
					cb.OnToggleFloat(!cb.AlwaysShowFloat)
				}
			},
		},
	)
	if cb.OnResetFloatPos != nil {
		items = append(items, &mygo.MenuItem{
			Label: "重置悬浮胶囊位置",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				cb.OnResetFloatPos()
			},
		})
	}
	if cb.OnCopyLastTranscript != nil {
		lastTrim := strings.TrimSpace(cb.LastTranscript)
		items = append(items, &mygo.MenuItem{
			Label:    "复制上次识别结果",
			Disabled: lastTrim == "",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				cb.OnCopyLastTranscript()
			},
		})
	}
	if cb.OnCopyTranscript != nil || cb.OnOpenRecentFile != nil {
		var recentSub []*mygo.MenuItem
		if len(cb.RecentTranscripts) == 0 {
			recentSub = append(recentSub, &mygo.MenuItem{
				Label:    "暂无识别记录",
				Disabled: true,
			})
		} else {
			for _, rec := range cb.RecentTranscripts {
				item := rec
				recentSub = append(recentSub, &mygo.MenuItem{
					Label: item.Label,
					Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
						if cb.OnCopyTranscript != nil {
							cb.OnCopyTranscript(item.Text)
						}
					},
				})
			}
		}
		if cb.OnOpenRecentFile != nil || cb.OnClearRecent != nil {
			recentSub = append(recentSub, &mygo.MenuItem{Type: mygo.MenuItemSeparator})
		}
		if cb.OnOpenRecentFile != nil {
			recentSub = append(recentSub, &mygo.MenuItem{
				Label: "打开明文记录文件 (recent_transcripts.txt)",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					cb.OnOpenRecentFile()
				},
			})
		}
		if cb.OnClearRecent != nil {
			recentSub = append(recentSub, &mygo.MenuItem{
				Label:    "清空最近 10 条记录",
				Disabled: len(cb.RecentTranscripts) == 0,
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					cb.OnClearRecent()
				},
			})
		}
		items = append(items, &mygo.MenuItem{
			Label:   fmt.Sprintf("最近识别记录（%d/10）", len(cb.RecentTranscripts)),
			Submenu: recentSub,
		})
	}
	items = append(items,
		&mygo.MenuItem{
			Label:   "暂停监听",
			Type:    mygo.MenuItemCheckbox,
			Checked: paused,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnTogglePause != nil {
					cb.OnTogglePause(!paused)
				}
			},
		},
		&mygo.MenuItem{
			Label: "重新加载配置 / 插件",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnReload != nil {
					cb.OnReload()
				}
			},
		},
		&mygo.MenuItem{
			Label: "打开设置...",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnOpenSettings != nil {
					cb.OnOpenSettings()
				}
			},
		},
	)
	if cb.OnOpenLogsDir != nil {
		items = append(items, &mygo.MenuItem{
			Label: "打开日志目录",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				cb.OnOpenLogsDir()
			},
		})
	}
	items = append(items,
		&mygo.MenuItem{Type: mygo.MenuItemSeparator},
		&mygo.MenuItem{
			Label: "退出 VoiceKey",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnQuit != nil {
					cb.OnQuit()
				}
			},
		},
	)
	return mygo.NewMenu(items)
}

// NewAppTray creates the system tray icon using mygo.NewTray.
func NewAppTray(
	iconPNG []byte,
	statusLine string,
	channels []vktypes.ChannelInfo,
	activeID string,
	mics []audio.DeviceInfo,
	activeMicID string,
	paused bool,
	cb TrayCallbacks,
) (*mygo.Tray, error) {
	return mygo.NewTray(mygo.TrayOptions{
		ID:             "do.j3.voicekey.tray",
		Icon:           iconPNG,
		IconIsTemplate: runtime.GOOS == "darwin",
		ToolTip:        TrayToolTipWithHook(paused, !cb.HookMissing),
		Menu:           BuildTrayMenu(statusLine, channels, activeID, mics, activeMicID, paused, cb),
	})
}

// TrayToolTip returns a status-aware system tray tooltip string.
func TrayToolTip(paused bool) string {
	return TrayToolTipWithHook(paused, true)
}

// TrayToolTipWithHook returns a status-aware tooltip that surfaces missing global hotkey permission.
func TrayToolTipWithHook(paused, hookActive bool) string {
	if !hookActive {
		return "VoiceKey · ⚠ 辅助功能未授权"
	}
	if paused {
		return "VoiceKey · 已暂停"
	}
	return "VoiceKey"
}
