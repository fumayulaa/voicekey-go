package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	SettingsWidth  = 860
	SettingsHeight = 600
)

// SettingsPage enumerates all VoiceKey Settings & Onboarding sections.
type SettingsPage string

const (
	PageOnboarding SettingsPage = "onboarding"
	PageRecognize  SettingsPage = "recognize"
	PagePlugins    SettingsPage = "plugins"
	PageAccounts   SettingsPage = "accounts"
	PageCompare    SettingsPage = "compare"
	PageJev        SettingsPage = "jev"
	PageHotkeys    SettingsPage = "hotkeys"
	PageAudio      SettingsPage = "audio"
	PageOutput     SettingsPage = "output"
	PageGeneral    SettingsPage = "general"
)

type navItem struct {
	page  SettingsPage
	label string
}

var settingsNavItems = []navItem{
	{PageOnboarding, "向导"},
	{PageRecognize, "识别"},
	{PagePlugins, "插件与路由"},
	{PageAccounts, "账号"},
	{PageCompare, "通道对比"},
	{PageJev, "Jev 择优"},
	{PageHotkeys, "快捷键"},
	{PageAudio, "音频"},
	{PageOutput, "输出"},
	{PageGeneral, "通用"},
}

var (
	settingsSidebarBg = s.Hex("#f4f5f8")
	settingsMainBg    = s.Hex("#ffffff")
	settingsCardBg    = s.Hex("#f8f9fc")
	settingsBorder    = s.Hex("#e3e6ef")
	settingsTextMain  = s.Hex("#111827")
	settingsTextMute  = s.Hex("#6b7280")
	settingsAccent    = s.Hex("#5b46f6")
	settingsWhite     = s.Hex("#ffffff")
	settingsDanger    = s.Hex("#dc2626")

	cardStyle = s.Of(
		s.Width(s.Fill),
		s.Padding(14),
		s.Radius(12),
		s.Background(settingsCardBg),
		s.BorderWidth(1),
		s.BorderColor(settingsBorder),
	)
	pageTitleStyle = s.Of(s.FontSize(20), s.FontWeight(s.Bold), s.TextColor(settingsTextMain))
	bodyStyle      = s.Of(s.FontSize(13), s.TextColor(settingsTextMain))
	mutedStyle     = s.Of(s.FontSize(12), s.TextColor(settingsTextMute))
)

// AccountState tracks login state and cookie input for qwenapp / bageshuo.
type AccountState struct {
	ID       string
	Name     string
	Domain   string
	LoginURL string
	LoggedIn *ui.Signal[bool]
	Cookie   *ui.Signal[string]
	Status   *ui.Signal[string]
}

// SettingsState holds all reactive state across every Settings & Onboarding page.
type SettingsState struct {
	ActivePage *ui.Signal[SettingsPage]
	// Onboarding steps: 0=权限, 1=麦克风电平, 2=试说体验
	OnboardingStep *ui.Signal[int]
	PermGranted    *ui.Signal[bool]
	MicLevel       *ui.Signal[float32]
	TryText        *ui.Signal[string]

	// Recognize
	ActiveEngine      *ui.Signal[string]
	OfflineProgress   *ui.Signal[float64]
	StreamTyping      *ui.Signal[bool]
	PostSpeechSeconds *ui.Signal[float64]

	// Plugins & routing
	Plugins       *ui.Signal[[]vktypes.PluginManifest]
	InstallQuery  *ui.Signal[string]
	RoutingGroup  *ui.Signal[string]
	PendingPlugin *ui.Signal[*vktypes.PluginManifest]

	// Accounts
	QwenApp  *AccountState
	Bageshuo *AccountState

	// Compare
	CompareRows *ui.Signal[[]controller.CandidateRow]
	Comparing   *ui.Signal[bool]

	// Jev
	JevEnabled   *ui.Signal[bool]
	JevWaitMS    *ui.Signal[float64]
	JevThreshold *ui.Signal[string]

	// Hotkeys
	HoldKeyName *ui.Signal[string]
	TapKeyName  *ui.Signal[string]

	// Audio
	SelectedMic     *ui.Signal[string]
	SoundEnabled    *ui.Signal[bool]
	VolumeDucking   *ui.Signal[bool]
	VolumeReduction *ui.Signal[float64]

	// Output
	PasteFallback *ui.Signal[bool]
	AddTrailing   *ui.Signal[bool]

	// General
	OpenAtLogin *ui.Signal[bool]
	Theme       *ui.Signal[string] // system | light | dark

	// Hooks
	OnOpenAtLoginChanged func(bool)
	OnThemeChanged       func(string)
	OnStartCompare       func()
	OnStopCompare        func()
	OnInstallPlugin      func(id string)
	OnTogglePlugin       func(id string, enabled bool)
	OnRemovePlugin       func(id string)
	OnApproveDeepLink    func(vktypes.PluginManifest)
	OnDenyDeepLink       func()
	OnSaveCookie         func(accountID, cookie string)
	OnOpenWebLogin       func(account *AccountState)
}

// NewSettingsState initializes all Settings & Onboarding signals with safe defaults.
func NewSettingsState() *SettingsState {
	return &SettingsState{
		ActivePage:        ui.NewSignal(PageRecognize),
		OnboardingStep:    ui.NewSignal(0),
		PermGranted:       ui.NewSignal(false),
		MicLevel:          ui.NewSignal[float32](0),
		TryText:           ui.NewSignal(""),
		ActiveEngine:      ui.NewSignal("doubao"),
		OfflineProgress:   ui.NewSignal[float64](0),
		StreamTyping:      ui.NewSignal(true),
		PostSpeechSeconds: ui.NewSignal[float64](1.5),
		Plugins:           ui.NewSignalFunc([]vktypes.PluginManifest(nil), equalManifests),
		InstallQuery:      ui.NewSignal(""),
		RoutingGroup:      ui.NewSignal("group/default"),
		PendingPlugin:     ui.NewSignal[*vktypes.PluginManifest](nil),
		QwenApp: &AccountState{
			ID:       "qwenapp",
			Name:     "通义千问 App (qwenapp)",
			Domain:   "qianwen.com",
			LoginURL: "https://tongyi.aliyun.com/qianwen/",
			LoggedIn: ui.NewSignal(false),
			Cookie:   ui.NewSignal(""),
			Status:   ui.NewSignal("未登录"),
		},
		Bageshuo: &AccountState{
			ID:       "bageshuo",
			Name:     "八哥说 (bageshuo)",
			Domain:   "bageshuo.com",
			LoginURL: "https://www.bageshuo.com/",
			LoggedIn: ui.NewSignal(false),
			Cookie:   ui.NewSignal(""),
			Status:   ui.NewSignal("未登录"),
		},
		CompareRows:     ui.NewSignalFunc([]controller.CandidateRow(nil), equalRows),
		Comparing:       ui.NewSignal(false),
		JevEnabled:      ui.NewSignal(true),
		JevWaitMS:       ui.NewSignal[float64](2500),
		JevThreshold:    ui.NewSignal("two_thirds"),
		HoldKeyName:     ui.NewSignal("Right Alt"),
		TapKeyName:      ui.NewSignal("Ctrl+Shift+Space"),
		SelectedMic:     ui.NewSignal("系统默认麦克风"),
		SoundEnabled:    ui.NewSignal(true),
		VolumeDucking:   ui.NewSignal(false),
		VolumeReduction: ui.NewSignal[float64](75),
		PasteFallback:   ui.NewSignal(true),
		AddTrailing:     ui.NewSignal(false),
		OpenAtLogin:     ui.NewSignal(false),
		Theme:           ui.NewSignal("system"),
	}
}

func equalManifests(a, b []vktypes.PluginManifest) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Version != b[i].Version || a[i].Enabled != b[i].Enabled {
			return false
		}
	}
	return true
}

func equalRows(a, b []controller.CandidateRow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SettingsWindowOptions returns the standard 860x600 Settings window configuration.
func SettingsWindowOptions() mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:     "VoiceKey 设置",
		Width:     SettingsWidth,
		Height:    SettingsHeight,
		MinWidth:  720,
		MinHeight: 480,
	}
}

// PollAccountCookies polls mygo.Cookies.List for HttpOnly cookies matching acc.Domain.
// Call from a background goroutine after opening a WebView login window.
func PollAccountCookies(acc *AccountState, stop <-chan struct{}, interval time.Duration) {
	if acc == nil {
		return
	}
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			cookies, err := mygo.Cookies.List(mygo.CookieFilter{Domain: acc.Domain})
			if err != nil || len(cookies) == 0 {
				continue
			}
			hasHTTPOnly := false
			parts := make([]string, 0, len(cookies))
			for _, c := range cookies {
				if c.HTTPOnly {
					hasHTTPOnly = true
				}
				parts = append(parts, c.Name+"="+c.Value)
			}
			if hasHTTPOnly || len(parts) > 0 {
				acc.Cookie.Set(strings.Join(parts, "; "))
				acc.LoggedIn.Set(true)
				acc.Status.Set("已通过 WebView 同步 Cookie")
				return
			}
		}
	}
}

// SettingsView renders the full 860x600 Settings & Onboarding interface.
func SettingsView(state *SettingsState) func() {
	return func() {
		ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Background(settingsMainBg))).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill))).Children(func() {
				// Left navigation sidebar.
				ui.Column().
					Style(s.Of(
						s.Width(180),
						s.Height(s.Fill),
						s.Padding(12),
						s.Gap(4),
						s.Background(settingsSidebarBg),
						s.BorderWidth(1),
						s.BorderColor(settingsBorder),
					)).
					Children(func() {
						ui.Text("VoiceKey").Style(s.Of(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
						ui.Box().Style(s.Height(8))
						ui.Dynamic(func() {
							active := state.ActivePage.Get()
							for _, item := range settingsNavItems {
								it := item
								btnStyle := s.Width(s.Fill)
								if active == it.page {
									btnStyle = s.Of(s.Width(s.Fill), s.Background(settingsAccent), s.TextColor(settingsWhite))
								}
								ui.Button(it.label).Style(btnStyle).OnClick(func() {
									state.ActivePage.Set(it.page)
								})
							}
						})
					})

				// Main content area.
				ui.Column().
					Style(s.Of(s.Grow(1), s.Height(s.Fill), s.Padding(24), s.Gap(16))).
					Children(func() {
						ui.Dynamic(func() {
							if pending := state.PendingPlugin.Get(); pending != nil {
								DeepLinkConfirmView(pending, func() {
									m := *pending
									state.PendingPlugin.Set(nil)
									if state.OnApproveDeepLink != nil {
										state.OnApproveDeepLink(m)
									}
								}, func() {
									state.PendingPlugin.Set(nil)
									if state.OnDenyDeepLink != nil {
										state.OnDenyDeepLink()
									}
								})()
								return
							}

							switch state.ActivePage.Get() {
							case PageOnboarding:
								renderOnboarding(state)
							case PageRecognize:
								renderRecognize(state)
							case PagePlugins:
								renderPlugins(state)
							case PageAccounts:
								renderAccounts(state)
							case PageCompare:
								renderCompare(state)
							case PageJev:
								renderJev(state)
							case PageHotkeys:
								renderHotkeys(state)
							case PageAudio:
								renderAudio(state)
							case PageOutput:
								renderOutput(state)
							case PageGeneral:
								renderGeneral(state)
							}
						})
					})
			})
		})
	}
}

func renderOnboarding(state *SettingsState) {
	ui.Text("首次使用向导").Style(pageTitleStyle)
	step := state.OnboardingStep.Get()
	ui.Row().Style(s.Gap(8)).Children(func() {
		labels := []string{"1. 权限", "2. 麦克风电平", "3. 试说体验"}
		for i, l := range labels {
			idx := i
			st := s.Of()
			if step == idx {
				st = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
			}
			ui.Button(l).Style(st).OnClick(func() { state.OnboardingStep.Set(idx) })
		}
	})

	ui.Box().Style(cardStyle).Children(func() {
		switch step {
		case 0:
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text("系统权限检查").Style(s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				ui.Text(func() string {
					if state.PermGranted.Get() {
						return "辅助功能与麦克风权限已就绪"
					}
					return "请授予辅助功能 / 全局快捷键与麦克风权限"
				}).Style(mutedStyle)
				ui.Button("下一步：麦克风电平").OnClick(func() { state.OnboardingStep.Set(1) })
			})
		case 1:
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text("请对着麦克风说话以检测输入电平").Style(s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				renderMeterBars(state.MicLevel)
				ui.Button("下一步：试说体验").OnClick(func() { state.OnboardingStep.Set(2) })
			})
		default:
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text("试说体验：按住快捷键说话").Style(s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				ui.Text(func() string {
					if t := state.TryText.Get(); t != "" {
						return t
					}
					return "等待您的第一次语音输入..."
				}).Style(mutedStyle)
				ui.Button("完成向导").OnClick(func() { state.ActivePage.Set(PageRecognize) })
			})
		}
	})
}

func renderRecognize(state *SettingsState) {
	ui.Text("识别引擎").Style(pageTitleStyle)
	active := state.ActiveEngine.Get()
	ui.Row().Style(s.Gap(8)).Children(func() {
		for _, id := range []string{"doubao", "qwen", "wetype", "ifly", "baidu", "sogou"} {
			engID := id
			st := s.Of()
			if active == engID {
				st = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
			}
			ui.Button(engID).Style(st).OnClick(func() { state.ActiveEngine.Set(engID) })
		}
	})
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Switch(state.StreamTyping, "边说边上屏（流式 Diff 注入）")
			ui.Text(func() string {
				return fmt.Sprintf("停顿自动结束阈值：%.1f 秒", state.PostSpeechSeconds.Get())
			}).Style(bodyStyle)
			ui.Slider(state.PostSpeechSeconds, 1.0, 5.0)
			ui.Text(func() string {
				return fmt.Sprintf("离线模型下载进度：%.0f%%", state.OfflineProgress.Get()*100)
			}).Style(mutedStyle)
		})
	})
}

func renderPlugins(state *SettingsState) {
	ui.Text("插件与路由").Style(pageTitleStyle)
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.TextInput(state.InstallQuery).Style(s.Grow(1))
		ui.Button("安装 voicekey-plugin").OnClick(func() {
			if q := strings.TrimSpace(state.InstallQuery.Peek()); q != "" && state.OnInstallPlugin != nil {
				state.OnInstallPlugin(q)
			}
		})
	})
	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.Text("故障转移路由组：").Style(mutedStyle)
		ui.TextInput(state.RoutingGroup).Style(s.Width(220))
	})
	plugins := state.Plugins.Get()
	if len(plugins) == 0 {
		ui.Text("暂无已安装的 WASM 插件").Style(mutedStyle)
		return
	}
	for _, p := range plugins {
		pm := p
		ui.Box().Style(cardStyle).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.Text(fmt.Sprintf("%s (%s)", pm.Name, pm.Version)).Style(s.Of(s.FontSize(14), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
					ui.Text(pm.ID).Style(mutedStyle)
				})
				ui.Row().Style(s.Gap(8)).Children(func() {
					label := "启用"
					if pm.Enabled {
						label = "禁用"
					}
					ui.Button(label).OnClick(func() {
						if state.OnTogglePlugin != nil {
							state.OnTogglePlugin(pm.ID, !pm.Enabled)
						}
					})
					ui.Button("移除").Style(s.TextColor(settingsDanger)).OnClick(func() {
						if state.OnRemovePlugin != nil {
							state.OnRemovePlugin(pm.ID)
						}
					})
				})
			})
		})
	}
}

func renderAccounts(state *SettingsState) {
	ui.Text("账号与 Cookie").Style(pageTitleStyle)
	for _, acc := range []*AccountState{state.QwenApp, state.Bageshuo} {
		a := acc
		ui.Box().Style(cardStyle).Children(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Text(a.Name).Style(s.Of(s.FontSize(14), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
					ui.Text(func() string {
						return a.Status.Get()
					}).Style(s.Of(s.FontSize(12), s.TextColor(settingsAccent)))
				})
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Align(s.Center))).Children(func() {
					ui.TextInput(a.Cookie).Style(s.Grow(1))
					ui.Button("保存 Cookie").OnClick(func() {
						if state.OnSaveCookie != nil {
							state.OnSaveCookie(a.ID, a.Cookie.Peek())
						}
					})
					ui.Button("WebView 登录").OnClick(func() {
						if state.OnOpenWebLogin != nil {
							state.OnOpenWebLogin(a)
						}
					})
				})
			})
		})
	}
}

func renderCompare(state *SettingsState) {
	ui.Text("通道对比").Style(pageTitleStyle)
	ui.Row().Style(s.Gap(8)).Children(func() {
		ui.Button("开始对比").OnClick(func() {
			state.Comparing.Set(true)
			if state.OnStartCompare != nil {
				state.OnStartCompare()
			}
		})
		ui.Button("停止").OnClick(func() {
			state.Comparing.Set(false)
			if state.OnStopCompare != nil {
				state.OnStopCompare()
			}
		})
	})
	rows := state.CompareRows.Get()
	if len(rows) == 0 {
		ui.Text("点击「开始对比」进行多引擎实时竞速与延迟评估").Style(mutedStyle)
		return
	}
	for _, r := range rows {
		rowData := r
		ui.Box().Style(cardStyle).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Text(rowData.Name).Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				ui.Text(fmt.Sprintf("%s · %dms", rowData.State.String(), rowData.LatencyMS)).Style(s.Of(s.FontSize(12), s.TextColor(settingsAccent)))
			})
		})
	}
}

func renderJev(state *SettingsState) {
	ui.Text("Jev 智能择优").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Switch(state.JevEnabled, "启用 Jev 多通道自动择优")
			ui.Text(func() string {
				return fmt.Sprintf("2/3 完成后宽限等待：%.0f ms", state.JevWaitMS.Get())
			}).Style(bodyStyle)
			ui.Slider(state.JevWaitMS, 500, 5000)
			ui.Text(func() string {
				return "触发策略：" + state.JevThreshold.Get()
			}).Style(mutedStyle)
		})
	})
}

func renderHotkeys(state *SettingsState) {
	ui.Text("快捷键").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(func() string {
				return "长按说话：" + state.HoldKeyName.Get()
			}).Style(bodyStyle)
			ui.Text(func() string {
				return "点按开关：" + state.TapKeyName.Get()
			}).Style(bodyStyle)
		})
	})
}

func renderAudio(state *SettingsState) {
	ui.Text("音频与麦克风").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
			ui.Text(func() string {
				return "当前麦克风：" + state.SelectedMic.Get()
			}).Style(bodyStyle)
			renderMeterBars(state.MicLevel)
			ui.Switch(state.SoundEnabled, "播放开始 / 处理 / 错误提示音")
			ui.Switch(state.VolumeDucking, "录音期间平滑压低系统音量")
			ui.Text(func() string {
				return fmt.Sprintf("压低幅度：%.0f%%", state.VolumeReduction.Get())
			}).Style(mutedStyle)
			ui.Slider(state.VolumeReduction, 10, 95)
		})
	})
}

// renderMeterBars renders a 20-bar live level meter using Painter.
// Strictly uses .Peek() inside Draw so no untracked reactive reads occur.
func renderMeterBars(levelSig *ui.Signal[float32]) {
	ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(28))).Draw(func(p *ui.Painter, r ui.Rect) {
		level := levelSig.Peek()
		const bars = 20
		gap := float32(4)
		barW := (r.W - float32(bars-1)*gap) / float32(bars)
		active := int(level * float32(bars))
		for i := range bars {
			bx := r.X + float32(i)*(barW+gap)
			c := s.Hex("#e5e7eb")
			if i < active {
				if i < 12 {
					c = waveCyan
				} else if i < 17 {
					c = waveViolet
				} else {
					c = waveMagenta
				}
			}
			p.Fill(ui.Rect{X: bx, Y: r.Y + 2, W: barW, H: r.H - 4}, c, 3)
		}
	})
}

func renderOutput(state *SettingsState) {
	ui.Text("输出方式").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Switch(state.PasteFallback, "当目标应用不支持直接注入时使用剪贴板粘贴")
			ui.Switch(state.AddTrailing, "句末自动补充空格")
		})
	})
}

func renderGeneral(state *SettingsState) {
	ui.Text("通用设置").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Switch(state.OpenAtLogin, "开机自动启动")
			theme := state.Theme.Get()
			ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
				ui.Text("外观主题：").Style(bodyStyle)
				for _, th := range []string{"system", "light", "dark"} {
					themeID := th
					st := s.Of()
					if theme == themeID {
						st = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
					}
					ui.Button(themeID).Style(st).OnClick(func() {
						state.Theme.Set(themeID)
						if state.OnThemeChanged != nil {
							state.OnThemeChanged(themeID)
						}
					})
				}
			})
			ui.Text(func() string {
				if state.PermGranted.Get() {
					return "权限状态：已授权"
				}
				return "权限状态：待授权"
			}).Style(mutedStyle)
		})
	})
}

// DeepLinkConfirmView renders the mandatory permission confirmation modal for
// voicekey://plugin/add deep links before any plugin is installed or enabled.
func DeepLinkConfirmView(manifest *vktypes.PluginManifest, onApprove, onDeny func()) func() {
	return func() {
		ui.Box().
			Style(s.Of(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Padding(24),
				s.Radius(14),
				s.Background(settingsCardBg),
				s.BorderWidth(1),
				s.BorderColor(settingsDanger),
			)).
			Children(func() {
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
					ui.Text("确认安装外部插件").Style(s.Of(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(settingsDanger)))
					if manifest != nil {
						ui.Text(fmt.Sprintf("%s (%s) v%s", manifest.Name, manifest.ID, manifest.Version)).Style(s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
						if manifest.SourceURL != "" {
							ui.Text("来源：" + manifest.SourceURL).Style(mutedStyle)
						}
						if len(manifest.Permissions) == 0 {
							ui.Text("此插件未申请额外敏感权限").Style(mutedStyle)
						} else {
							ui.Text("申请的权限：").Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
							for _, perm := range manifest.Permissions {
								ui.Text(fmt.Sprintf("• [%s] %s — %s", perm.Kind, perm.Target, perm.Reason)).Style(bodyStyle)
							}
						}
					}
					ui.Row().Style(s.Gap(12)).Children(func() {
						ui.Button("拒绝").OnClick(func() {
							if onDeny != nil {
								onDeny()
							}
						})
						ui.Button("信任并安装").
							Style(s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))).
							OnClick(func() {
								if onApprove != nil {
									onApprove()
								}
							})
					})
				})
			})
	}
}
