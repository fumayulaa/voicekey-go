package ui

import (
	"github.com/egoist/mygo"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// TrayCallbacks handles system tray menu actions.
type TrayCallbacks struct {
	OnSelectChannel func(id string)
	OnTogglePause   func(paused bool)
	OnOpenSettings  func()
	OnQuit          func()
}

// BuildTrayMenu constructs the tray menu with status line, engine/plugin/group
// radio selector, pause toggle, open settings, and quit.
func BuildTrayMenu(
	statusLine string,
	channels []vktypes.ChannelInfo,
	activeID string,
	paused bool,
	cb TrayCallbacks,
) *mygo.Menu {
	items := []*mygo.MenuItem{
		{Label: statusLine, Disabled: true},
		{Type: mygo.MenuItemSeparator},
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
	pauseLabel := "暂停监听"
	if paused {
		pauseLabel = "恢复监听"
	}
	items = append(items,
		&mygo.MenuItem{Type: mygo.MenuItemSeparator},
		&mygo.MenuItem{
			Label:   pauseLabel,
			Type:    mygo.MenuItemCheckbox,
			Checked: paused,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if cb.OnTogglePause != nil {
					cb.OnTogglePause(!paused)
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
	paused bool,
	cb TrayCallbacks,
) (*mygo.Tray, error) {
	return mygo.NewTray(mygo.TrayOptions{
		ID:             "do.j3.voicekey.tray",
		Icon:           iconPNG,
		IconIsTemplate: true,
		ToolTip:        "VoiceKey",
		Menu:           BuildTrayMenu(statusLine, channels, activeID, paused, cb),
	})
}
