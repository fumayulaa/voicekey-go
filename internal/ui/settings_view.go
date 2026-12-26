package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/platform"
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
	settingsSubtleBg  = s.Hex("#eef2ff")
	settingsBorder    = s.Hex("#e3e6ef")
	settingsTextMain  = s.Hex("#111827")
	settingsTextMute  = s.Hex("#6b7280")
	settingsAccent    = s.Hex("#5b46f6")
	settingsSuccess   = s.Hex("#059669")
	settingsWarning   = s.Hex("#d97706")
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
	MultiChannels     *ui.Signal[[]string]
	OfflineProgress   *ui.Signal[float64]
	StreamTyping      *ui.Signal[bool]
	LiveText          *ui.Signal[bool]
	SilenceStop       *ui.Signal[bool]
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
	HoldKeyID         *ui.Signal[string]
	HoldKeyName       *ui.Signal[string]
	TapKeyName        *ui.Signal[string]
	RecordingHotkey   *ui.Signal[string] // "", "hold", "tap"
	AvailableHoldKeys []platform.HoldKey

	// Audio
	SelectedMic     *ui.Signal[string]
	SelectedMicID   *ui.Signal[string]
	AvailableMics   *ui.Signal[[]audio.DeviceInfo]
	SoundEnabled    *ui.Signal[bool]
	VolumeDucking   *ui.Signal[bool]
	VolumeReduction *ui.Signal[float64]

	// Output
	PasteFallback    *ui.Signal[bool]
	StripPunctuation *ui.Signal[bool]
	AddTrailing      *ui.Signal[bool]

	// General
	OpenAtLogin *ui.Signal[bool]
	Theme       *ui.Signal[string] // system | light | dark

	// Hooks
	OnPageChanged         func(SettingsPage)
	OnSelectEngine        func(id string)
	OnMultiChannelsChange func(ids []string)
	OnSettingsSync        func()
	OnOpenAtLoginChanged  func(bool)
	OnThemeChanged        func(string)
	OnStartCompare        func()
	OnStopCompare         func()
	OnInstallPlugin       func(id string)
	OnTogglePlugin        func(id string, enabled bool)
	OnRemovePlugin        func(id string)
	OnApproveDeepLink     func(vktypes.PluginManifest)
	OnDenyDeepLink        func()
	OnSaveCookie          func(accountID, cookie string)
	OnOpenWebLogin        func(account *AccountState)
	OnSelectHoldPreset    func(holdID, holdName string)
	OnStartRecordHotkey   func(isHold bool)
	OnCancelRecordHotkey  func()
	OnSelectMic           func(deviceID, deviceName string)
	OnRefreshMics         func()
	OnPreviewSound        func()
	OnRequestPermission   func()
	OnCompleteOnboarding  func()
}

// NewSettingsState initializes all Settings & Onboarding signals with safe defaults.
func NewSettingsState() *SettingsState {
	return &SettingsState{
		ActivePage:        ui.NewSignal(PageRecognize),
		OnboardingStep:    ui.NewSignal(0),
		PermGranted:       ui.NewSignal(true),
		MicLevel:          ui.NewSignal[float32](0),
		TryText:           ui.NewSignal(""),
		ActiveEngine:      ui.NewSignal("doubao"),
		MultiChannels:     ui.NewSignalFunc([]string{"doubao", "qwen"}, slices.Equal[[]string]),
		OfflineProgress:   ui.NewSignal[float64](0),
		StreamTyping:      ui.NewSignal(true),
		LiveText:          ui.NewSignal(true),
		SilenceStop:       ui.NewSignal(true),
		PostSpeechSeconds: ui.NewSignal[float64](1.5),
		Plugins:           ui.NewSignalFunc([]vktypes.PluginManifest(nil), equalManifests),
		InstallQuery:      ui.NewSignal(""),
		RoutingGroup:      ui.NewSignal("group/default"),
		PendingPlugin:     ui.NewSignal[*vktypes.PluginManifest](nil),
		QwenApp: &AccountState{
			ID:       "qwenapp",
			Name:     "通义千问 App (qwenapp)",
			Domain:   "qianwen.com",
			LoginURL: "https://www.qianwen.com/",
			LoggedIn: ui.NewSignal(false),
			Cookie:   ui.NewSignal(""),
			Status:   ui.NewSignal("未登录"),
		},
		Bageshuo: &AccountState{
			ID:       "bageshuo",
			Name:     "叭哥说 (bageshuo)",
			Domain:   "youdao.com",
			LoginURL: "https://shared.youdao.com/dict/application/bageshuo-login-h5/index.html",
			LoggedIn: ui.NewSignal(false),
			Cookie:   ui.NewSignal(""),
			Status:   ui.NewSignal("未登录"),
		},
		CompareRows:       ui.NewSignalFunc([]controller.CandidateRow(nil), equalRows),
		Comparing:         ui.NewSignal(false),
		JevEnabled:        ui.NewSignal(false),
		JevWaitMS:         ui.NewSignal[float64](2500),
		JevThreshold:      ui.NewSignal("twoThirds"),
		HoldKeyID:         ui.NewSignal("rightAlt"),
		HoldKeyName:       ui.NewSignal("右 Alt"),
		TapKeyName:        ui.NewSignal("右 Ctrl"),
		RecordingHotkey:   ui.NewSignal(""),
		AvailableHoldKeys: platform.AvailableHoldKeys(),
		SelectedMic:       ui.NewSignal("系统默认麦克风"),
		SelectedMicID:     ui.NewSignal(""),
		AvailableMics:     ui.NewSignalFunc([]audio.DeviceInfo(nil), slices.Equal[[]audio.DeviceInfo]),
		SoundEnabled:      ui.NewSignal(false),
		VolumeDucking:     ui.NewSignal(false),
		VolumeReduction:   ui.NewSignal[float64](70),
		PasteFallback:     ui.NewSignal(true),
		StripPunctuation:  ui.NewSignal(false),
		AddTrailing:       ui.NewSignal(false),
		OpenAtLogin:       ui.NewSignal(false),
		Theme:             ui.NewSignal("system"),
	}
}

func (st *SettingsState) notifySync() {
	if st.OnSettingsSync != nil {
		st.OnSettingsSync()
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
						s.Width(186),
						s.Height(s.Fill),
						s.Padding(14),
						s.Gap(4),
						s.Background(settingsSidebarBg),
						s.BorderWidth(1),
						s.BorderColor(settingsBorder),
					)).
					Children(func() {
						ui.Text("VoiceKey").Style(s.Of(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
						ui.Text("Pure-Go · WASM ABI v1").Style(s.Of(s.FontSize(10), s.TextColor(settingsTextMute)))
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
									if state.OnPageChanged != nil {
										state.OnPageChanged(it.page)
									}
								})
							}
						})
					})

				// Main content area.
				ui.Column().
					Style(s.Of(s.Grow(1), s.Height(s.Fill), s.Padding(22), s.Gap(12))).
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
			ui.Button(l).Style(st).OnClick(func() {
				state.OnboardingStep.Set(idx)
				if state.OnPageChanged != nil {
					state.OnPageChanged(PageOnboarding)
				}
			})
		}
	})

	ui.Box().Style(cardStyle).Children(func() {
		switch step {
		case 0:
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text("系统权限检查").Style(s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				ui.Text(func() string {
					if state.PermGranted.Get() {
						return "全局键盘钩子、辅助功能与麦克风权限已就绪"
					}
					return "请授予辅助功能 / 全局快捷键与麦克风权限"
				}).Style(mutedStyle)
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.Button("重新检测权限").OnClick(func() {
						if state.OnRequestPermission != nil {
							state.OnRequestPermission()
						}
					})
					ui.Button("下一步：麦克风电平").
						Style(s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))).
						OnClick(func() {
							state.OnboardingStep.Set(1)
							if state.OnPageChanged != nil {
								state.OnPageChanged(PageOnboarding)
							}
						})
				})
			})
		case 1:
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text("请对着麦克风说话以检测输入电平").Style(s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				renderMeterBars(state.MicLevel)
				ui.Button("下一步：试说体验").
					Style(s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))).
					OnClick(func() {
						state.OnboardingStep.Set(2)
						if state.OnPageChanged != nil {
							state.OnPageChanged(PageOnboarding)
						}
					})
			})
		default:
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text(func() string {
					return fmt.Sprintf("试说体验：长按 %s 或点按 %s 说话", state.HoldKeyName.Get(), state.TapKeyName.Get())
				}).Style(s.Of(s.FontSize(15), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				ui.Text(func() string {
					if t := state.TryText.Get(); t != "" {
						return t
					}
					return "等待您的第一次语音输入..."
				}).Style(mutedStyle)
				ui.Button("完成向导并保存").
					Style(s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))).
					OnClick(func() {
						state.ActivePage.Set(PageRecognize)
						if state.OnCompleteOnboarding != nil {
							state.OnCompleteOnboarding()
						}
					})
			})
		}
	})
}

type engineOption struct {
	id    string
	label string
}

var engineRow1 = []engineOption{
	{"doubao", "豆包语音"},
	{"wetype", "微信输入法"},
	{"qwen", "通义千问"},
	{"iflytek", "科大讯飞"},
	{"baidu", "百度语音"},
	{"sogou", "搜狗语音"},
}

var engineRow2 = []engineOption{
	{"chatterfly", "Chatterfly"},
	{"qwenapp", "千问 App"},
	{"bageshuo", "叭哥说"},
	{"all", "多渠道挑选 (Pick)"},
	{"group/default", "智能容灾组"},
}

var multiCandidateEngines = []engineOption{
	{"doubao", "豆包"},
	{"wetype", "微信"},
	{"qwen", "千问"},
	{"iflytek", "讯飞"},
	{"baidu", "百度"},
	{"sogou", "搜狗"},
	{"chatterfly", "Chatterfly"},
}

func renderRecognize(state *SettingsState) {
	ui.Text("识别引擎与流式上屏").Style(pageTitleStyle)
	active := state.ActiveEngine.Get()

	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
			ui.Text("当前语音通道（支持 9 路云端内置引擎、多通道 Pick 并发竞速与容灾路由组）").Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
			for _, row := range [][]engineOption{engineRow1, engineRow2} {
				opts := row
				ui.Row().Style(s.Gap(6)).Children(func() {
					for _, opt := range opts {
						eng := opt
						st := s.Of()
						if active == eng.id {
							st = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
						}
						ui.Button(eng.label).Style(st).OnClick(func() {
							state.ActiveEngine.Set(eng.id)
							if state.OnSelectEngine != nil {
								state.OnSelectEngine(eng.id)
							} else {
								state.notifySync()
							}
						})
					}
				})
			}

			if active == "all" {
				selectedMulti := state.MultiChannels.Get()
				ui.Box().
					Style(s.Of(s.Width(s.Fill), s.Padding(10), s.Radius(8), s.Background(settingsSubtleBg))).
					Children(func() {
						ui.Column().Style(s.Gap(6)).Children(func() {
							ui.Text("多渠道并发列表（至少保留 2 个通道，按历史采纳频次自动排序）：").Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.TextColor(settingsAccent)))
							ui.Row().Style(s.Gap(6)).Children(func() {
								for _, mOpt := range multiCandidateEngines {
									mo := mOpt
									on := slices.Contains(selectedMulti, mo.id)
									bst := s.Of()
									if on {
										bst = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
									}
									ui.Button(mo.label).Style(bst).OnClick(func() {
										cur := append([]string(nil), state.MultiChannels.Peek()...)
										if slices.Contains(cur, mo.id) {
											if len(cur) <= 2 {
												return
											}
											cur = slices.DeleteFunc(cur, func(x string) bool { return x == mo.id })
										} else {
											cur = append(cur, mo.id)
										}
										state.MultiChannels.Set(cur)
										if state.OnMultiChannelsChange != nil {
											state.OnMultiChannelsChange(cur)
										} else {
											state.notifySync()
										}
									})
								}
							})
						})
					})
			}
		})
	})

	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Switch(state.StreamTyping, "边说边上屏（流式 Diff 注入）")
				ui.Switch(state.LiveText, "HUD 胶囊实时显示流式字幕")
			})
			ui.Switch(state.SilenceStop, "点按模式下说话停顿后自动结束录音")
			ui.Box().
				Style(s.Of(
					s.Width(s.Fill),
					s.Padding(10),
					s.Radius(8),
					s.Background(settingsSubtleBg),
				)).
				Children(func() {
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Text("流式管线安全保障（已启用同窗控件与光标偏移保护）").Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.TextColor(settingsAccent)))
						ui.Text("16kHz/20ms 实时帧 + 200ms 前导静音 + 1s 预录环零丢字 → 增量公共前缀 Diff 改写 → 切窗/挪光标自动转 HUD 待确认").Style(mutedStyle)
					})
				})
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Text(func() string {
					return fmt.Sprintf("停顿自动结束阈值：%.1f 秒（说话电平 > 0.3 触发语音段）", state.PostSpeechSeconds.Get())
				}).Style(bodyStyle)
				ui.Button("应用参数").OnClick(func() { state.notifySync() })
			})
			ui.Slider(state.PostSpeechSeconds, 1.0, 5.0)
		})
	})
}

func renderPlugins(state *SettingsState) {
	ui.Text("WASM 插件沙盒与容灾路由").Style(pageTitleStyle)
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.TextInput(state.InstallQuery).Style(s.Grow(1))
		ui.Button("安装 voicekey-plugin").
			Style(s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))).
			OnClick(func() {
				if q := strings.TrimSpace(state.InstallQuery.Peek()); q != "" && state.OnInstallPlugin != nil {
					state.OnInstallPlugin(q)
				}
			})
	})
	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.Text("故障转移路由组：").Style(mutedStyle)
		ui.TextInput(state.RoutingGroup).Style(s.Width(240))
		ui.Text("策略：smart（指数退避冷却 + 自动摘除故障节点）").Style(mutedStyle)
	})
	plugins := state.Plugins.Get()
	if len(plugins) == 0 {
		ui.Text("暂无已安装的 WASM 插件").Style(mutedStyle)
		return
	}
	ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Grow(1))).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
			for _, p := range plugins {
				pm := p
				hosts := "禁联网（纯离线沙盒）"
				if len(pm.Net.AllowedHosts) > 0 {
					hosts = "允许域名：" + strings.Join(pm.Net.AllowedHosts, ", ")
				}
				shaShort := pm.SHA256
				if len(shaShort) > 16 {
					shaShort = shaShort[:16] + "…"
				}
				ui.Box().Style(cardStyle).Children(func() {
					ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
						ui.Column().Style(s.Gap(4)).Children(func() {
							ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
								ui.Text(fmt.Sprintf("%s (v%s)", pm.Name, pm.Version)).Style(s.Of(s.FontSize(14), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
								statusTxt := "已启用"
								statusCol := settingsSuccess
								if !pm.Enabled {
									statusTxt = "已禁用"
									statusCol = settingsTextMute
								}
								ui.Text(statusTxt).Style(s.Of(s.FontSize(11), s.FontWeight(s.Bold), s.TextColor(statusCol)))
							})
							ui.Text(fmt.Sprintf("ID: %s · ABI %s · %s", pm.ID, pm.API, hosts)).Style(mutedStyle)
							if shaShort != "" {
								ui.Text("SHA-256: " + shaShort + " · 64MiB 内存上限 · 私网 SSRF 拦截").Style(s.Of(s.FontSize(11), s.TextColor(settingsTextMute)))
							}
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
		})
	})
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

func formatCompareBadge(st controller.RowState, latencyMS uint64) (string, s.Color) {
	switch st {
	case controller.RowListen:
		if latencyMS > 0 {
			return fmt.Sprintf("流式输出中 · 首字 %dms", latencyMS), settingsAccent
		}
		return "流式输出中", settingsAccent
	case controller.RowWait:
		return "收尾确认中…", settingsWarning
	case controller.RowFinal:
		return fmt.Sprintf("已完成 · %dms", latencyMS), settingsSuccess
	case controller.RowError:
		return "未识别 / 异常", settingsDanger
	default:
		return "已跳过", settingsTextMute
	}
}

func renderCompare(state *SettingsState) {
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
		ui.Text("多通道实时流式竞速对比").Style(pageTitleStyle)
		ui.Text(func() string {
			if state.Comparing.Get() {
				return "● 实时流式采集中（同一 16kHz 音频流扇出）"
			}
			return "就绪 · 对比首字流式响应、动态修正与终态延迟"
		}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Bold), s.TextColor(settingsAccent)))
	})

	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.Button("开始对比").
			Style(s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))).
			OnClick(func() {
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
		ui.Text("点击「开始对比」进行多引擎实时流式竞速与延迟评估").Style(mutedStyle)
		return
	}

	ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Grow(1))).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
			for _, r := range rows {
				rowData := r
				badgeTxt, badgeCol := formatCompareBadge(rowData.State, rowData.LatencyMS)
				lat := rowData.LatencyMS
				st := rowData.State

				ui.Box().
					Style(s.Of(
						s.Width(s.Fill),
						s.PaddingX(14),
						s.PaddingY(10),
						s.Radius(10),
						s.Background(settingsCardBg),
						s.BorderWidth(1),
						s.BorderColor(settingsBorder),
					)).
					Children(func() {
						ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(4))).Children(func() {
							ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
								ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
									ui.Text(rowData.Name).Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
									if rowData.ProviderID != "" && rowData.ProviderID != rowData.Name {
										ui.Text(rowData.ProviderID).Style(s.Of(s.FontSize(11), s.TextColor(settingsTextMute)))
									}
								})
								ui.Row().Style(s.Of(s.Gap(10), s.Align(s.Center))).Children(func() {
									ui.Box().Style(s.Of(s.Width(110), s.Height(8))).Draw(func(p *ui.Painter, br ui.Rect) {
										p.Fill(br, s.Hex("#e5e7eb"), 4)
										if lat == 0 && st != controller.RowListen {
											return
										}
										frac := float32(lat) / 320.0
										if frac < 0.12 {
											frac = 0.12
										}
										if frac > 1.0 {
											frac = 1.0
										}
										barCol := waveCyan
										if st == controller.RowListen {
											barCol = waveViolet
										} else if lat > 200 {
											barCol = waveMagenta
										}
										p.Fill(ui.Rect{X: br.X, Y: br.Y, W: br.W * frac, H: br.H}, barCol, 4)
									})
									ui.Text(badgeTxt).Style(s.Of(s.FontSize(11), s.FontWeight(s.Bold), s.TextColor(badgeCol)))
								})
							})

							transcript := rowData.Text
							txtCol := settingsTextMain
							if rowData.Err != "" {
								transcript = "错误：" + rowData.Err
								txtCol = settingsDanger
							} else if transcript == "" {
								transcript = "正在推送 16kHz 语音流，等待首个流式分片..."
								txtCol = settingsTextMute
							} else if rowData.State == controller.RowListen {
								transcript = FormatStreamingPreview(transcript, true, true, 36)
							} else {
								transcript = FormatStreamingPreview(transcript, false, false, 38)
							}
							ui.Text(transcript).Style(s.Of(s.FontSize(13), s.TextColor(txtCol), s.SingleLine(true)))
						})
					})
			}
		})
	})
}

func renderJev(state *SettingsState) {
	ui.Text("Jev 智能择优").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Switch(state.JevEnabled, "启用 Jev 多通道定稿自动择优上屏")
			ui.Text(func() string {
				return fmt.Sprintf("达到比例阈值后宽限等待：%.0f ms", state.JevWaitMS.Get())
			}).Style(bodyStyle)
			ui.Slider(state.JevWaitMS, 500, 5000)
			curTh := state.JevThreshold.Get()
			ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
				ui.Text("触发比例：").Style(bodyStyle)
				for _, opt := range []struct{ id, label string }{
					{"half", "1/2 定稿"},
					{"twoThirds", "2/3 定稿"},
					{"all", "全部定稿"},
				} {
					o := opt
					bst := s.Of()
					if curTh == o.id {
						bst = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
					}
					ui.Button(o.label).Style(bst).OnClick(func() {
						state.JevThreshold.Set(o.id)
						state.notifySync()
					})
				}
				ui.Button("保存 Jev 设置").OnClick(func() { state.notifySync() })
			})
		})
	})
}

func renderHotkeys(state *SettingsState) {
	ui.Text("全局快捷键配置").Style(pageTitleStyle)
	recMode := state.RecordingHotkey.Get()

	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Text(func() string {
					if recMode == "hold" {
						return "长按说话：请按下组合键或功能键…（Esc 取消）"
					}
					return "长按说话（按住录音，松手识别）：" + state.HoldKeyName.Get()
				}).Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))

				if recMode == "hold" {
					ui.Button("取消录制").OnClick(func() {
						state.RecordingHotkey.Set("")
						if state.OnCancelRecordHotkey != nil {
							state.OnCancelRecordHotkey()
						}
					})
				} else {
					ui.Button("录制自定义组合").OnClick(func() {
						state.RecordingHotkey.Set("hold")
						if state.OnStartRecordHotkey != nil {
							state.OnStartRecordHotkey(true)
						}
					})
				}
			})

			curHoldID := strings.ToLower(state.HoldKeyID.Get())
			ui.Row().Style(s.Gap(6)).Children(func() {
				for _, hk := range state.AvailableHoldKeys {
					k := hk
					bst := s.Of()
					if curHoldID == strings.ToLower(k.ID) || (curHoldID == "rightalt" && k.ID == "ralt") || (curHoldID == "rightctrl" && k.ID == "rctrl") || (curHoldID == "rightshift" && k.ID == "rshift") {
						bst = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
					}
					ui.Button(k.Name).Style(bst).OnClick(func() {
						state.RecordingHotkey.Set("")
						state.HoldKeyID.Set(k.ID)
						state.HoldKeyName.Set(k.Name)
						if state.OnSelectHoldPreset != nil {
							state.OnSelectHoldPreset(k.ID, k.Name)
						} else {
							state.notifySync()
						}
					})
				}
			})
		})
	})

	ui.Box().Style(cardStyle).Children(func() {
		ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text(func() string {
					if recMode == "tap" {
						return "点按开关：请按下单个修饰键或组合键…（Esc 取消）"
					}
					return "点按开关（点按开始，停顿或再点结束）：" + state.TapKeyName.Get()
				}).Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				ui.Text("支持区分左右 Ctrl / Alt / Shift / Win(⌘) 单键点按或修饰键组合").Style(mutedStyle)
			})

			if recMode == "tap" {
				ui.Button("取消录制").OnClick(func() {
					state.RecordingHotkey.Set("")
					if state.OnCancelRecordHotkey != nil {
						state.OnCancelRecordHotkey()
					}
				})
			} else {
				ui.Button("录制点按快捷键").
					Style(s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))).
					OnClick(func() {
						state.RecordingHotkey.Set("tap")
						if state.OnStartRecordHotkey != nil {
							state.OnStartRecordHotkey(false)
						}
					})
			}
		})
	})
}

func renderAudio(state *SettingsState) {
	ui.Text("音频与麦克风").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Text(func() string {
					return "当前麦克风：" + state.SelectedMic.Get()
				}).Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(settingsTextMain)))
				ui.Button("刷新设备").OnClick(func() {
					if state.OnRefreshMics != nil {
						state.OnRefreshMics()
					}
				})
			})

			curMicID := state.SelectedMicID.Get()
			mics := state.AvailableMics.Get()
			ui.Row().Style(s.Gap(6)).Children(func() {
				defStyle := s.Of()
				if curMicID == "" {
					defStyle = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
				}
				ui.Button("系统默认").Style(defStyle).OnClick(func() {
					state.SelectedMicID.Set("")
					state.SelectedMic.Set("系统默认麦克风")
					if state.OnSelectMic != nil {
						state.OnSelectMic("", "系统默认麦克风")
					} else {
						state.notifySync()
					}
				})
				for i, d := range mics {
					if i >= 3 {
						break
					}
					dev := d
					label := FormatStreamingPreview(dev.Name, false, false, 16)
					bst := s.Of()
					if curMicID == dev.ID {
						bst = s.Of(s.Background(settingsAccent), s.TextColor(settingsWhite))
					}
					ui.Button(label).Style(bst).OnClick(func() {
						state.SelectedMicID.Set(dev.ID)
						state.SelectedMic.Set(dev.Name)
						if state.OnSelectMic != nil {
							state.OnSelectMic(dev.ID, dev.Name)
						} else {
							state.notifySync()
						}
					})
				}
			})

			renderMeterBars(state.MicLevel)

			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Switch(state.SoundEnabled, "播放开始 / 处理 / 错误提示音")
				ui.Button("试听提示音").OnClick(func() {
					if state.OnPreviewSound != nil {
						state.OnPreviewSound()
					}
				})
			})
			ui.Switch(state.VolumeDucking, "录音期间平滑压低系统输出音量")
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Text(func() string {
					return fmt.Sprintf("压低幅度：%.0f%%", state.VolumeReduction.Get())
				}).Style(mutedStyle)
				ui.Button("保存音频设置").OnClick(func() { state.notifySync() })
			})
			ui.Slider(state.VolumeReduction, 20, 100)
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
	ui.Text("文本输出与后处理").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Switch(state.PasteFallback, "优先使用单线程剪贴板事务粘贴（自动快照并在 500ms 后无损还原）")
			ui.Switch(state.StripPunctuation, "自动去除句末标点符号")
			ui.Switch(state.AddTrailing, "英文/句末自动补充尾随空格")
			ui.Button("保存输出设置").OnClick(func() { state.notifySync() })
		})
	})
}

func renderGeneral(state *SettingsState) {
	ui.Text("通用设置").Style(pageTitleStyle)
	ui.Box().Style(cardStyle).Children(func() {
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Switch(state.OpenAtLogin, "开机自动启动")
				ui.Button("应用开机自启").OnClick(func() {
					if state.OnOpenAtLoginChanged != nil {
						state.OnOpenAtLoginChanged(state.OpenAtLogin.Peek())
					} else {
						state.notifySync()
					}
				})
			})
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
					return "权限状态：全局快捷键与音频采集已授权"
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
