package ui

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/stats"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	SettingsWidth     = 820
	SettingsHeight    = 580
	SettingsMinWidth  = 700
	SettingsMinHeight = 480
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
	PageStats      SettingsPage = "stats"
	PageGeneral    SettingsPage = "general"
)

type navItem struct {
	page  SettingsPage
	label string
}

type navGroup struct {
	title string
	items []navItem
}

var settingsNavGroups = []navGroup{
	{
		title: "语音识别",
		items: []navItem{
			{PageRecognize, "识别"},
			{PageCompare, "通道对比"},
			{PageJev, "Jev 择优"},
			{PageAccounts, "账号"},
		},
	},
	{
		title: "输入与输出",
		items: []navItem{
			{PageHotkeys, "快捷键"},
			{PageAudio, "音频"},
			{PageOutput, "输出"},
			{PageStats, "统计与记录"},
		},
	},
	{
		title: "扩展与系统",
		items: []navItem{
			{PagePlugins, "插件与路由"},
			{PageGeneral, "通用"},
			{PageOnboarding, "向导"},
		},
	},
}

type settingsPalette struct {
	IsDark        bool
	SidebarBg     s.Color
	MainBg        s.Color
	CardBg        s.Color
	InputBg       s.Color
	Border        s.Color
	TextMain      s.Color
	TextMute      s.Color
	Accent        s.Color
	AccentHover   s.Color
	Success       s.Color
	SuccessBg     s.Color
	Warning       s.Color
	WarnText      s.Color
	WarnBg        s.Color
	WarnBorder    s.Color
	Danger        s.Color
	DangerBorder  s.Color
	DangerHoverBg s.Color
	White         s.Color
	TrackBg       s.Color
	BtnBg         s.Color
	BtnHoverBg    s.Color
	NavHoverBg    s.Color
	NavActiveBg   s.Color
	NavActiveText s.Color

	CardStyle       s.Attr
	BtnStyle        s.Attr
	PrimaryBtnStyle s.Attr
	NavBtnStyle     s.Attr
	NavActiveStyle  s.Attr
	NavGroupStyle   s.Attr
	InputStyle      s.Attr
	DangerBtnStyle  s.Attr
	PageTitleStyle  s.Attr
	SectionTitle    s.Attr
	BodyStyle       s.Attr
	MutedStyle      s.Attr
	TnumBadgeStyle  s.Attr
	KeycapStyle     s.Attr
}

func buildSettingsPalette(p settingsPalette) settingsPalette {
	p.CardStyle = s.Of(
		s.Width(s.Fill),
		s.Padding(14),
		s.Radius(12),
		s.Background(p.CardBg),
		s.BorderWidth(1),
		s.BorderColor(p.Border),
	)
	p.BtnStyle = s.Of(
		s.Height(30),
		s.PaddingX(12),
		s.Radius(8),
		s.FontSize(12.5),
		s.Background(p.BtnBg),
		s.TextColor(p.TextMain),
		s.BorderWidth(1),
		s.BorderColor(p.Border),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(p.BtnHoverBg)),
	)
	p.PrimaryBtnStyle = s.Of(
		s.Height(30),
		s.PaddingX(12),
		s.Radius(8),
		s.FontSize(12.5),
		s.FontWeight(s.Semibold),
		s.Background(p.Accent),
		s.TextColor(p.White),
		s.BorderWidth(1),
		s.BorderColor(p.Accent),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(p.AccentHover), s.BorderColor(p.AccentHover)),
	)
	p.NavBtnStyle = s.Of(
		s.Width(s.Fill),
		s.Height(30),
		s.PaddingX(10),
		s.Radius(8),
		s.FontSize(13),
		s.Justify(s.Start),
		s.TextAlign(s.Start),
		s.Background(s.Transparent),
		s.TextColor(p.TextMute),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(p.NavHoverBg), s.TextColor(p.TextMain)),
	)
	p.NavActiveStyle = s.Of(
		s.Width(s.Fill),
		s.Height(30),
		s.PaddingX(10),
		s.Radius(8),
		s.FontSize(13),
		s.FontWeight(s.Semibold),
		s.Justify(s.Start),
		s.TextAlign(s.Start),
		s.Background(p.NavActiveBg),
		s.TextColor(p.NavActiveText),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
	)
	p.NavGroupStyle = s.Of(
		s.FontSize(11),
		s.FontWeight(s.Semibold),
		s.LetterSpacing(0.6),
		s.TextColor(p.TextMute),
		s.PaddingX(10),
		s.PaddingTop(3),
		s.PaddingBottom(1),
	)
	p.InputStyle = s.Of(
		s.Height(32),
		s.PaddingX(10),
		s.Radius(8),
		s.FontSize(13),
		s.Background(p.InputBg),
		s.TextColor(p.TextMain),
		s.BorderWidth(1),
		s.BorderColor(p.Border),
	)
	p.DangerBtnStyle = s.Of(
		s.Height(30),
		s.PaddingX(12),
		s.Radius(8),
		s.FontSize(12.5),
		s.Background(p.BtnBg),
		s.TextColor(p.Danger),
		s.BorderWidth(1),
		s.BorderColor(p.DangerBorder),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(p.DangerHoverBg)),
	)
	p.PageTitleStyle = s.Of(s.FontSize(19), s.FontWeight(s.Bold), s.TextColor(p.TextMain))
	p.SectionTitle = s.Of(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(p.TextMain))
	p.BodyStyle = s.Of(s.FontSize(13), s.LineHeight(1.4), s.TextColor(p.TextMain))
	p.MutedStyle = s.Of(s.FontSize(12), s.LineHeight(1.4), s.TextColor(p.TextMute))
	p.TnumBadgeStyle = s.Of(
		s.PaddingX(8),
		s.PaddingY(2),
		s.Radius(6),
		s.Background(p.NavActiveBg),
	)
	p.KeycapStyle = s.Of(
		s.PaddingX(9),
		s.PaddingY(3),
		s.Radius(7),
		s.Background(p.BtnBg),
		s.BorderWidth(1),
		s.BorderColor(p.Border),
	)
	return p
}

var (
	settingsLightPalette  settingsPalette
	settingsDarkPalette   settingsPalette
	settingsSystemPalette settingsPalette
)

func init() {
	light := settingsPalette{
		IsDark:        false,
		SidebarBg:     s.Hex("#f5f6f9"),
		MainBg:        s.Hex("#ffffff"),
		CardBg:        s.Hex("#f8f9fc"),
		InputBg:       s.Hex("#ffffff"),
		Border:        s.Hex("#e2e5ef"),
		TextMain:      s.Hex("#111827"),
		TextMute:      s.Hex("#5b6475"),
		Accent:        s.Hex("#4f46e5"),
		AccentHover:   s.Hex("#4338ca"),
		Success:       s.Hex("#059669"),
		SuccessBg:     s.Hex("#ecfdf5"),
		Warning:       s.Hex("#d97706"),
		WarnText:      s.Hex("#92400e"),
		WarnBg:        s.Hex("#fffbeb"),
		WarnBorder:    s.Hex("#f59e0b"),
		Danger:        s.Hex("#dc2626"),
		DangerBorder:  s.Hex("#fca5a5"),
		DangerHoverBg: s.Hex("#fef2f2"),
		White:         s.Hex("#ffffff"),
		TrackBg:       s.Hex("#e5e7eb"),
		BtnBg:         s.Hex("#ffffff"),
		BtnHoverBg:    s.Hex("#f1f3f8"),
		NavHoverBg:    s.Hex("#eceef4"),
		NavActiveBg:   s.Hex("#e8ebff"),
		NavActiveText: s.Hex("#3730a3"),
	}
	dark := settingsPalette{
		IsDark:        true,
		SidebarBg:     s.Hex("#131620"),
		MainBg:        s.Hex("#0e1017"),
		CardBg:        s.Hex("#171b26"),
		InputBg:       s.Hex("#131620"),
		Border:        s.Hex("#272d3f"),
		TextMain:      s.Hex("#f3f4f8"),
		TextMute:      s.Hex("#a3adc2"),
		Accent:        s.Hex("#6366f1"),
		AccentHover:   s.Hex("#4f46e5"),
		Success:       s.Hex("#34d399"),
		SuccessBg:     s.Hex("#102a22"),
		Warning:       s.Hex("#fbbf24"),
		WarnText:      s.Hex("#fde68a"),
		WarnBg:        s.Hex("#2b2110"),
		WarnBorder:    s.Hex("#92400e"),
		Danger:        s.Hex("#f87171"),
		DangerBorder:  s.Hex("#7f1d1d"),
		DangerHoverBg: s.Hex("#2b171b"),
		White:         s.Hex("#ffffff"),
		TrackBg:       s.Hex("#262c3e"),
		BtnBg:         s.Hex("#1e2333"),
		BtnHoverBg:    s.Hex("#282f44"),
		NavHoverBg:    s.Hex("#1c2130"),
		NavActiveBg:   s.Hex("#252a47"),
		NavActiveText: s.Hex("#c7d2fe"),
	}
	sys := settingsPalette{
		IsDark:        false,
		SidebarBg:     s.LightDark(light.SidebarBg, dark.SidebarBg),
		MainBg:        s.LightDark(light.MainBg, dark.MainBg),
		CardBg:        s.LightDark(light.CardBg, dark.CardBg),
		InputBg:       s.LightDark(light.InputBg, dark.InputBg),
		Border:        s.LightDark(light.Border, dark.Border),
		TextMain:      s.LightDark(light.TextMain, dark.TextMain),
		TextMute:      s.LightDark(light.TextMute, dark.TextMute),
		Accent:        s.LightDark(light.Accent, dark.Accent),
		AccentHover:   s.LightDark(light.AccentHover, dark.AccentHover),
		Success:       s.LightDark(light.Success, dark.Success),
		SuccessBg:     s.LightDark(light.SuccessBg, dark.SuccessBg),
		Warning:       s.LightDark(light.Warning, dark.Warning),
		WarnText:      s.LightDark(light.WarnText, dark.WarnText),
		WarnBg:        s.LightDark(light.WarnBg, dark.WarnBg),
		WarnBorder:    s.LightDark(light.WarnBorder, dark.WarnBorder),
		Danger:        s.LightDark(light.Danger, dark.Danger),
		DangerBorder:  s.LightDark(light.DangerBorder, dark.DangerBorder),
		DangerHoverBg: s.LightDark(light.DangerHoverBg, dark.DangerHoverBg),
		White:         light.White,
		TrackBg:       s.LightDark(light.TrackBg, dark.TrackBg),
		BtnBg:         s.LightDark(light.BtnBg, dark.BtnBg),
		BtnHoverBg:    s.LightDark(light.BtnHoverBg, dark.BtnHoverBg),
		NavHoverBg:    s.LightDark(light.NavHoverBg, dark.NavHoverBg),
		NavActiveBg:   s.LightDark(light.NavActiveBg, dark.NavActiveBg),
		NavActiveText: s.LightDark(light.NavActiveText, dark.NavActiveText),
	}
	settingsLightPalette = buildSettingsPalette(light)
	settingsDarkPalette = buildSettingsPalette(dark)
	settingsSystemPalette = buildSettingsPalette(sys)
}

func resolveSettingsPalette(theme string) settingsPalette {
	switch strings.ToLower(strings.TrimSpace(theme)) {
	case "dark":
		return settingsDarkPalette
	case "light":
		return settingsLightPalette
	default:
		return settingsSystemPalette
	}
}

func watchBoolChange(sig *ui.Signal[bool], onChange func(bool)) {
	if sig == nil || onChange == nil {
		return
	}
	initialized := false
	ui.Watch(func() bool { return sig.Get() }, func(v, _ bool) {
		if !initialized {
			initialized = true
			return
		}
		onChange(v)
	})
}

func watchFloatDebounced(sig *ui.Signal[float64], delay time.Duration, onChange func(float64)) {
	if sig == nil || onChange == nil {
		return
	}
	initialized := false
	var mu sync.Mutex
	var timer *time.Timer
	ui.Watch(func() float64 { return sig.Get() }, func(v, _ float64) {
		if !initialized {
			initialized = true
			return
		}
		mu.Lock()
		if timer != nil {
			timer.Stop()
		}
		val := v
		timer = time.AfterFunc(delay, func() {
			onChange(val)
		})
		mu.Unlock()
	})
}

func themedSwitch(sig *ui.Signal[bool], label string, pal settingsPalette, onChange ...func(bool)) {
	if len(onChange) > 0 && onChange[0] != nil {
		watchBoolChange(sig, onChange[0])
	}
	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center), s.MinWidth(0))).Children(func() {
		ui.Switch(sig, "")
		ui.Text(label).Style(pal.BodyStyle)
	})
}

func themedSwitchDesc(sig *ui.Signal[bool], title, desc string, pal settingsPalette, onChange ...func(bool)) {
	if len(onChange) > 0 && onChange[0] != nil {
		watchBoolChange(sig, onChange[0])
	}
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(10), s.Align(s.Start))).Children(func() {
		ui.Box().Style(s.Of(s.NoShrink(true), s.PaddingTop(2))).Children(func() {
			ui.Switch(sig, "")
		})
		ui.Column().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(2))).Children(func() {
			ui.Text(title).Style(s.Of(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(pal.TextMain)))
			ui.Text(desc).Style(pal.MutedStyle)
		})
	})
}

func resolveActiveMicInfo(mics []audio.DeviceInfo, selectedID string) (name string, isDefault bool, isVirtual bool) {
	if selectedID == "" {
		if smart, ok := audio.SelectSmartDefaultMicrophone(); ok {
			return smart.Name + " [智能避开虚拟静音麦]", false, false
		}
		for _, d := range mics {
			if d.IsDefault {
				return d.Name, true, audio.IsVirtualLoopbackName(d.Name)
			}
		}
		return "系统默认麦克风", true, false
	}
	for _, d := range mics {
		if d.ID == selectedID {
			return d.Name, d.IsDefault, audio.IsVirtualLoopbackName(d.Name)
		}
	}
	return selectedID, false, audio.IsVirtualLoopbackName(selectedID)
}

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
	VolumeDucking    *ui.Signal[bool]
	VolumeReduction  *ui.Signal[float64]
	VoicePrivacyMode *ui.Signal[string] // off | standard | strong

	// Output
	PasteFallback     *ui.Signal[bool]
	StripPunctuation  *ui.Signal[bool]
	AddTrailing       *ui.Signal[bool]
	FocusChangeAction *ui.Signal[string] // confirm | discard | paste

	// Stats & History
	HistoryEnabled *ui.Signal[bool]
	StatsPeriod    *ui.Signal[string] // today | 7d | 30d | all
	StatsSummary   *ui.Signal[stats.StatsSummary]
	HistoryRecords *ui.Signal[[]stats.UtteranceRecord]

	// General
	OpenAtLogin     *ui.Signal[bool]
	AlwaysShowFloat *ui.Signal[bool]
	Theme           *ui.Signal[string] // system | light | dark

	// Hooks
	OnPageChanged            func(SettingsPage)
	OnSelectEngine           func(id string)
	OnMultiChannelsChange    func(ids []string)
	OnSettingsSync           func()
	OnOpenAtLoginChanged     func(bool)
	OnAlwaysShowFloatChanged func(bool)
	OnThemeChanged           func(string)
	OnStartCompare           func()
	OnStopCompare            func()
	OnInstallPlugin          func(id string)
	OnTogglePlugin           func(id string, enabled bool)
	OnRemovePlugin           func(id string)
	OnApproveDeepLink        func(vktypes.PluginManifest)
	OnDenyDeepLink           func()
	OnSaveCookie             func(accountID, cookie string)
	OnOpenWebLogin           func(account *AccountState)
	OnSelectHoldPreset       func(holdID, holdName string)
	OnStartRecordHotkey      func(isHold bool)
	OnCancelRecordHotkey     func()
	OnSelectMic              func(deviceID, deviceName string)
	OnRefreshMics            func()
	OnPreviewSound           func()
	OnRequestPermission      func()
	OnCheckPermission        func()
	OnCompleteOnboarding     func()
	OnRefreshStats           func(period string)
	OnClearHistory           func(clearStats bool)
}

// NewSettingsState initializes all Settings & Onboarding signals with safe defaults.
func NewSettingsState() *SettingsState {
	defCfg := settings.DefaultSettings()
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
		HoldKeyID:         ui.NewSignal(defCfg.HoldKey),
		HoldKeyName:       ui.NewSignal(defCfg.HoldDisplayName()),
		TapKeyName:        ui.NewSignal(defCfg.TapDisplayName()),
		RecordingHotkey:   ui.NewSignal(""),
		AvailableHoldKeys: platform.AvailableHoldKeys(),
		SelectedMic:       ui.NewSignal("系统默认麦克风"),
		SelectedMicID:     ui.NewSignal(""),
		AvailableMics:     ui.NewSignalFunc([]audio.DeviceInfo(nil), slices.Equal[[]audio.DeviceInfo]),
		SoundEnabled:      ui.NewSignal(false),
		VolumeDucking:     ui.NewSignal(false),
		VolumeReduction:   ui.NewSignal[float64](70),
		VoicePrivacyMode:  ui.NewSignal(settings.VoicePrivacyStandard),
		PasteFallback:     ui.NewSignal(true),
		StripPunctuation:  ui.NewSignal(false),
		AddTrailing:       ui.NewSignal(false),
		FocusChangeAction: ui.NewSignal(settings.FocusChangeConfirm),
		HistoryEnabled:    ui.NewSignal(false),
		StatsPeriod:       ui.NewSignal("7d"),
		StatsSummary:      ui.NewSignalFunc(stats.StatsSummary{Period: "7d"}, func(_, _ stats.StatsSummary) bool { return false }),
		HistoryRecords:    ui.NewSignalFunc([]stats.UtteranceRecord(nil), func(_, _ []stats.UtteranceRecord) bool { return false }),
		OpenAtLogin:       ui.NewSignal(false),
		AlwaysShowFloat:   ui.NewSignal(true),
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

// SettingsWindowOptions returns the compact 820x580 Settings window configuration.
func SettingsWindowOptions() mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:     "VoiceKey 设置",
		Width:     SettingsWidth,
		Height:    SettingsHeight,
		MinWidth:  SettingsMinWidth,
		MinHeight: SettingsMinHeight,
	}
}

// pickAccountCookie validates the raw WebView cookie header against the
// account's login spec and returns only the required cookies. ok is false when
// the account has a known login spec whose mandatory cookies are absent, so a
// webview session that merely carries some non-login cookie is never mistaken
// for a completed login.
func pickAccountCookie(accID, raw string) (cookie string, ok bool) {
	var spec *settings.LoginSpec
	switch accID {
	case settings.QwenAppLogin.ID:
		spec = &settings.QwenAppLogin
	case settings.BageshuoLogin.ID:
		spec = &settings.BageshuoLogin
	}
	if spec != nil {
		picked, err := spec.Pick(raw)
		if err != nil || picked == "" {
			return "", false
		}
		return picked, true
	}
	if strings.TrimSpace(raw) == "" {
		return "", false
	}
	return raw, true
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
			parts := make([]string, 0, len(cookies))
			for _, c := range cookies {
				parts = append(parts, c.Name+"="+c.Value)
			}
			cookie, ok := pickAccountCookie(acc.ID, strings.Join(parts, "; "))
			if !ok {
				continue
			}
			acc.Cookie.Set(cookie)
			acc.LoggedIn.Set(true)
			acc.Status.Set("已通过 WebView 同步 Cookie")
			return
		}
	}
}

func scrollablePage(fn func()) {
	ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Grow(1))).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12), s.PaddingBottom(10))).Children(fn)
	})
}

// SettingsView renders the full 820x580 Settings & Onboarding interface.
func SettingsView(state *SettingsState) func() {
	return func() {
		ui.Dynamic(func() {
			themeName := state.Theme.Get()
			if cur := ui.Current(); cur != nil {
				switch strings.ToLower(strings.TrimSpace(themeName)) {
				case "dark":
					cur.SetTheme(ui.DarkTheme())
				case "light":
					cur.SetTheme(ui.LightTheme())
				default:
					cur.SetTheme(nil)
				}
			}
			pal := resolveSettingsPalette(themeName)
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Background(pal.MainBg))).Children(func() {
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill))).Children(func() {
					// Left navigation sidebar (3 semantic groups, borderless list, right divider only).
					ui.Column().
						Style(s.Of(
							s.Width(172),
							s.NoShrink(true),
							s.Height(s.Fill),
							s.Padding(10, 12),
							s.Gap(2),
							s.Background(pal.SidebarBg),
							s.BorderWidth(0, 1, 0, 0),
							s.BorderColor(pal.Border),
						)).
						Children(func() {
							ui.Column().Style(s.Of(s.NoShrink(true), s.PaddingX(10), s.PaddingTop(2), s.PaddingBottom(3), s.Gap(2))).Children(func() {
								ui.Text("VoiceKey").Style(s.Of(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(pal.TextMain)))
								ui.Text("语音输入 · Pure-Go").Style(s.Of(s.FontSize(11), s.TextColor(pal.TextMute)))
							})
							ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Grow(1))).Children(func() {
								ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(1))).Children(func() {
									ui.Dynamic(func() {
										active := state.ActivePage.Get()
										for _, grp := range settingsNavGroups {
											ui.Text(grp.title).Style(pal.NavGroupStyle)
											for _, item := range grp.items {
												it := item
												btnStyle := pal.NavBtnStyle
												if active == it.page {
													btnStyle = pal.NavActiveStyle
												}
												ui.Button(it.label).Style(btnStyle).OnClick(func() {
													state.ActivePage.Set(it.page)
													if state.OnPageChanged != nil {
														state.OnPageChanged(it.page)
													}
												})
											}
										}
									})
								})
							})
						})

					// Main content area.
					ui.Column().
						Style(s.Of(s.Grow(1), s.MinWidth(0), s.Height(s.Fill), s.Padding(20), s.Gap(12))).
						Children(func() {
							ui.Dynamic(func() {
								if pending := state.PendingPlugin.Get(); pending != nil {
									deepLinkConfirmViewWithPalette(pending, pal, func() {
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
									scrollablePage(func() { renderOnboarding(state, pal) })
								case PageRecognize:
									scrollablePage(func() { renderRecognize(state, pal) })
								case PagePlugins:
									renderPlugins(state, pal)
								case PageAccounts:
									scrollablePage(func() { renderAccounts(state, pal) })
								case PageCompare:
									renderCompare(state, pal)
								case PageJev:
									scrollablePage(func() { renderJev(state, pal) })
								case PageHotkeys:
									scrollablePage(func() { renderHotkeys(state, pal) })
								case PageAudio:
									scrollablePage(func() { renderAudio(state, pal) })
								case PageOutput:
									scrollablePage(func() { renderOutput(state, pal) })
								case PageStats:
									scrollablePage(func() { renderStats(state, pal) })
								case PageGeneral:
									scrollablePage(func() { renderGeneral(state, pal) })
								}
							})
						})
				})
			})
		})
	}
}

func renderOnboarding(state *SettingsState, pal settingsPalette) {
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
		ui.Column().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(2))).Children(func() {
			ui.Text("快速上手与权限引导").Style(pal.PageTitleStyle)
			ui.Text("3 步完成系统授权、麦克风检测与首次试说").Style(pal.MutedStyle)
		})
		ui.Button("跳过向导").Style(s.Of(s.NoShrink(true), pal.BtnStyle)).OnClick(func() {
			if state.OnCompleteOnboarding != nil {
				state.OnCompleteOnboarding()
			}
			state.ActivePage.Set(PageRecognize)
			if state.OnPageChanged != nil {
				state.OnPageChanged(PageRecognize)
			}
		})
	})

	step := state.OnboardingStep.Get()
	permGranted := state.PermGranted.Get()

	// Modern 3-step progress bar with status badges.
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
		steps := []struct {
			idx   int
			label string
			done  bool
		}{
			{0, "1. 权限授权", permGranted && step > 0},
			{1, "2. 麦克风检测", step > 1},
			{2, "3. 试说上手", false},
		}
		for _, stItem := range steps {
			it := stItem
			btnSt := pal.BtnStyle
			displayLabel := it.label
			if it.done {
				displayLabel = "✓ " + it.label
				btnSt = s.Of(pal.BtnStyle, s.Background(pal.SuccessBg), s.TextColor(pal.Success))
			} else if step == it.idx {
				btnSt = pal.PrimaryBtnStyle
			}
			ui.Button(displayLabel).Style(btnSt).OnClick(func() {
				if it.idx == 2 {
					state.TryText.Set("")
				}
				state.OnboardingStep.Set(it.idx)
				if state.OnPageChanged != nil {
					state.OnPageChanged(PageOnboarding)
				}
			})
		}
	})

	ui.Box().Style(pal.CardStyle).Children(func() {
		switch step {
		case 0:
			mics := state.AvailableMics.Get()
			curMicID := state.SelectedMicID.Get()
			activeMicName, _, _ := resolveActiveMicInfo(mics, curMicID)
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
				// Row 1: Accessibility / Global Hotkey Permission
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(10), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Column().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(4))).Children(func() {
						ui.Row().Style(s.Of(s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
							ui.Text("辅助功能与全局快捷键").Style(pal.SectionTitle)
							badgeTxt := "待授权"
							badgeCol := pal.WarnText
							badgeBg := pal.WarnBg
							if permGranted {
								badgeTxt = "✓ 已授权"
								badgeCol = pal.Success
								badgeBg = pal.SuccessBg
							}
							ui.Box().Style(s.Of(s.PaddingX(8), s.PaddingY(2), s.Radius(6), s.Background(badgeBg))).Children(func() {
								ui.Text(badgeTxt).Style(s.Of(s.FontSize(11.5), s.FontWeight(s.Semibold), s.TextColor(badgeCol)))
							})
						})
						ui.Text("用于监听全局快捷键并将识别文本实时注入当前光标位置（在系统设置中勾选后将自动检测生效）。").Style(pal.MutedStyle)
					})

					if !permGranted {
						ui.Row().Style(s.Of(s.NoShrink(true), s.Gap(6), s.Align(s.Center))).Children(func() {
							ui.Button("前往系统设置授权").Style(pal.PrimaryBtnStyle).OnClick(func() {
								if state.OnRequestPermission != nil {
									state.OnRequestPermission()
								}
							})
							ui.Button("重新检测").Style(pal.BtnStyle).OnClick(func() {
								if state.OnCheckPermission != nil {
									state.OnCheckPermission()
								} else if state.OnRequestPermission != nil {
									state.OnRequestPermission()
								}
							})
						})
					}
				})

				ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))

				// Row 2: Microphone Readiness
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(10), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Column().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(4))).Children(func() {
						ui.Row().Style(s.Of(s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
							ui.Text("麦克风音频采集").Style(pal.SectionTitle)
							micBadge := "默认设备"
							if len(mics) > 0 {
								micBadge = fmt.Sprintf("✓ 已检测到 %d 个设备", len(mics))
							}
							ui.Box().Style(s.Of(s.PaddingX(8), s.PaddingY(2), s.Radius(6), s.Background(pal.SuccessBg))).Children(func() {
								ui.Text(micBadge).Style(s.Of(s.FontSize(11.5), s.FontWeight(s.Semibold), s.FontFeatures("tnum"), s.TextColor(pal.Success)))
							})
						})
						ui.Text("当前设备：" + activeMicName + " · 首次录音若弹出系统麦克风授权窗请点击允许。").Style(pal.MutedStyle)
					})
				})

				ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))

				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					if permGranted {
						ui.Text("系统权限已就绪，可以继续检测麦克风收音。").Style(s.Of(s.FontSize(12), s.TextColor(pal.Success)))
					} else {
						ui.Text("提示：也可先继续下一步测试麦克风，稍后再完成辅助功能授权。").Style(pal.MutedStyle)
					}
					nextSt := pal.PrimaryBtnStyle
					if !permGranted {
						nextSt = pal.BtnStyle
					}
					ui.Button("下一步：麦克风检测").Style(nextSt).OnClick(func() {
						state.OnboardingStep.Set(1)
						if state.OnPageChanged != nil {
							state.OnPageChanged(PageOnboarding)
						}
					})
				})
			})

		case 1:
			mics := state.AvailableMics.Get()
			curMicID := state.SelectedMicID.Get()
			activeMicName, _, _ := resolveActiveMicInfo(mics, curMicID)
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Column().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(2))).Children(func() {
						ui.Text("请对着麦克风说话以检测输入电平").Style(pal.SectionTitle)
						ui.Text("当前收音设备：" + activeMicName).Style(pal.MutedStyle)
					})
					ui.Button("切换麦克风").Style(s.Of(s.NoShrink(true), pal.BtnStyle)).OnClick(func() {
						state.ActivePage.Set(PageAudio)
						if state.OnPageChanged != nil {
							state.OnPageChanged(PageAudio)
						}
					})
				})
				renderMeterBars(state.MicLevel, pal.TrackBg)
				ui.Dynamic(func() {
					if state.MicLevel.Get() > 0.08 {
						ui.Text("● 已检测到声音输入，麦克风收音正常").Style(s.Of(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(pal.Success)))
					} else {
						ui.Text("说话时电平条随音量跳动即表示麦克风收音正常").Style(pal.MutedStyle)
					}
				})
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Button("上一步").Style(pal.BtnStyle).OnClick(func() {
						state.OnboardingStep.Set(0)
						if state.OnPageChanged != nil {
							state.OnPageChanged(PageOnboarding)
						}
					})
					ui.Button("下一步：试说体验").
						Style(pal.PrimaryBtnStyle).
						OnClick(func() {
							state.OnboardingStep.Set(2)
							if state.OnPageChanged != nil {
								state.OnPageChanged(PageOnboarding)
							}
						})
				})
			})

		default:
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
				ui.Text("试说一句话，体验实时语音输入").Style(pal.SectionTitle)
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
					ui.Text("长按说话").Style(pal.MutedStyle)
					ui.Box().Style(pal.KeycapStyle).Children(func() {
						ui.Text(func() string { return state.HoldKeyName.Get() }).
							Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain), s.SingleLine(true)))
					})
					ui.Text("·  点按开关").Style(pal.MutedStyle)
					ui.Box().Style(pal.KeycapStyle).Children(func() {
						ui.Text(func() string { return state.TapKeyName.Get() }).
							Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain), s.SingleLine(true)))
					})
				})

				ui.Box().
					Style(s.Of(
						s.Width(s.Fill),
						s.Padding(12),
						s.Radius(10),
						s.Background(pal.InputBg),
						s.BorderWidth(1),
						s.BorderColor(pal.Border),
					)).
					Children(func() {
						ui.Dynamic(func() {
							if t := state.TryText.Get(); t != "" {
								ui.Text(t).Style(pal.BodyStyle)
							} else {
								ui.Text("按下上方快捷键说一句「你好，VoiceKey」，识别结果会实时显示在这里…").Style(pal.MutedStyle)
							}
						})
					})

				themedSwitch(state.OpenAtLogin, "开机自动启动 VoiceKey", pal, func(v bool) {
					if state.OnOpenAtLoginChanged != nil {
						state.OnOpenAtLoginChanged(v)
					} else {
						state.notifySync()
					}
				})

				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Button("上一步").Style(pal.BtnStyle).OnClick(func() {
						state.OnboardingStep.Set(1)
						if state.OnPageChanged != nil {
							state.OnPageChanged(PageOnboarding)
						}
					})
					ui.Button("完成设置并开始使用").
						Style(pal.PrimaryBtnStyle).
						OnClick(func() {
							if state.OnOpenAtLoginChanged != nil {
								state.OnOpenAtLoginChanged(state.OpenAtLogin.Peek())
							}
							state.ActivePage.Set(PageRecognize)
							if state.OnCompleteOnboarding != nil {
								state.OnCompleteOnboarding()
							}
						})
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

func renderRecognize(state *SettingsState, pal settingsPalette) {
	ui.Text("识别引擎与流式上屏").Style(pal.PageTitleStyle)
	active := state.ActiveEngine.Get()

	ui.Box().Style(pal.CardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(2))).Children(func() {
				ui.Text("当前语音通道").Style(pal.SectionTitle)
				ui.Text("支持 9 路云端内置引擎、多通道 Pick 并发竞速与容灾路由组").Style(pal.MutedStyle)
			})
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.GapX(6), s.GapY(6))).Children(func() {
				for _, opt := range append(append([]engineOption(nil), engineRow1...), engineRow2...) {
					eng := opt
					st := pal.BtnStyle
					if active == eng.id {
						st = pal.PrimaryBtnStyle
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

			if active == "all" {
				selectedMulti := state.MultiChannels.Get()
				ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
					ui.Text("多渠道并发列表（至少保留 2 个通道，按历史采纳频次自动排序）").Style(pal.MutedStyle)
					ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.GapX(6), s.GapY(6))).Children(func() {
						for _, mOpt := range multiCandidateEngines {
							mo := mOpt
							on := slices.Contains(selectedMulti, mo.id)
							bst := pal.BtnStyle
							if on {
								bst = pal.PrimaryBtnStyle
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
			}
		})
	})

	ui.Box().Style(pal.CardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
			ui.Text("流式上屏与停顿控制").Style(pal.SectionTitle)
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Justify(s.SpaceBetween), s.Gap(10), s.Align(s.Center))).Children(func() {
				themedSwitch(state.StreamTyping, "边说边上屏（流式 Diff 注入）", pal, func(bool) { state.notifySync() })
				themedSwitch(state.LiveText, "HUD 胶囊实时显示流式字幕", pal, func(bool) { state.notifySync() })
			})
			themedSwitch(state.SilenceStop, "点按模式下说话停顿后自动结束录音", pal, func(bool) { state.notifySync() })
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			ui.Text("16kHz 实时流式注入 · 切窗或挪动光标时自动转 HUD 待确认，防止误上屏").Style(pal.MutedStyle)
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Justify(s.SpaceBetween), s.Gap(8), s.Align(s.Center))).Children(func() {
				ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
					ui.Text("停顿自动结束阈值").Style(pal.BodyStyle)
					ui.Box().Style(pal.TnumBadgeStyle).Children(func() {
						ui.Text(func() string {
							return fmt.Sprintf("%.1f s", state.PostSpeechSeconds.Get())
						}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.FontFeatures("tnum"), s.TextColor(pal.NavActiveText)))
					})
				})
				ui.Button("应用参数").Style(pal.BtnStyle).OnClick(func() { state.notifySync() })
			})
			watchFloatDebounced(state.PostSpeechSeconds, 200*time.Millisecond, func(float64) { state.notifySync() })
			ui.Slider(state.PostSpeechSeconds, 1.0, 5.0)
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween))).Children(func() {
				ui.Text("1.0 s（更快结束）").Style(s.Of(s.FontSize(11), s.FontFeatures("tnum"), s.TextColor(pal.TextMute)))
				ui.Text("5.0 s（允许长停顿）").Style(s.Of(s.FontSize(11), s.FontFeatures("tnum"), s.TextColor(pal.TextMute)))
			})
		})
	})
}

func renderPlugins(state *SettingsState, pal settingsPalette) {
	ui.Text("WASM 插件沙盒与容灾路由").Style(pal.PageTitleStyle)
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.TextInput(state.InstallQuery).Placeholder("输入插件 ID 或 voicekey:// 安装链接").Style(s.Of(s.Grow(1), s.MinWidth(0), pal.InputStyle))
		ui.Button("安装 voicekey-plugin").
			Style(s.Of(s.NoShrink(true), pal.PrimaryBtnStyle)).
			OnClick(func() {
				if q := strings.TrimSpace(state.InstallQuery.Peek()); q != "" && state.OnInstallPlugin != nil {
					state.OnInstallPlugin(q)
				}
			})
	})
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.Text("故障转移路由组：").Style(pal.MutedStyle)
		ui.TextInput(state.RoutingGroup).Style(s.Of(s.Width(200), pal.InputStyle))
		ui.Text("策略：smart（指数退避冷却 + 自动摘除故障节点）").Style(pal.MutedStyle)
	})
	plugins := state.Plugins.Get()
	if len(plugins) == 0 {
		ui.Box().Style(pal.CardStyle).Children(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(4))).Children(func() {
				ui.Text("暂无已安装的 WASM 插件").Style(pal.SectionTitle)
				ui.Text("在上方输入插件 ID，或点击浏览器中的 voicekey:// 安装链接即可导入；插件默认在离线受限沙盒内运行。").Style(pal.MutedStyle)
			})
		})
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
				ui.Box().Style(pal.CardStyle).Children(func() {
					ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(12), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
						ui.Column().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(4))).Children(func() {
							ui.Row().Style(s.Of(s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
								ui.Text(fmt.Sprintf("%s (v%s)", pm.Name, pm.Version)).Style(s.Of(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain)))
								statusTxt := "已启用"
								statusCol := pal.Success
								statusBg := pal.SuccessBg
								if !pm.Enabled {
									statusTxt = "已禁用"
									statusCol = pal.TextMute
									statusBg = pal.TrackBg
								}
								ui.Box().Style(s.Of(s.PaddingX(7), s.PaddingY(2), s.Radius(6), s.Background(statusBg))).Children(func() {
									ui.Text(statusTxt).Style(s.Of(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(statusCol)))
								})
							})
							ui.Text(fmt.Sprintf("ID: %s · ABI %s · %s", pm.ID, pm.API, hosts)).Style(pal.MutedStyle)
							if shaShort != "" {
								ui.Text("SHA-256: " + shaShort + " · 64MiB 内存上限 · 私网 SSRF 拦截").Style(s.Of(s.FontSize(11.5), s.TextColor(pal.TextMute)))
							}
						})
						ui.Row().Style(s.Of(s.NoShrink(true), s.Gap(8))).Children(func() {
							label := "启用"
							if pm.Enabled {
								label = "禁用"
							}
							ui.Button(label).Style(pal.BtnStyle).OnClick(func() {
								if state.OnTogglePlugin != nil {
									state.OnTogglePlugin(pm.ID, !pm.Enabled)
								}
							})
							ui.Button("移除").Style(pal.DangerBtnStyle).OnClick(func() {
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

func renderAccounts(state *SettingsState, pal settingsPalette) {
	ui.Text("账号与 Cookie").Style(pal.PageTitleStyle)
	ui.Text("Cookie 仅保存在本机凭据库中，输入框默认掩码保护；推荐使用 WebView 一键同步。").Style(pal.MutedStyle)
	for _, acc := range []*AccountState{state.QwenApp, state.Bageshuo} {
		a := acc
		placeholder := "粘贴完整 Cookie，或点击右侧 WebView 登录"
		switch a.ID {
		case "qwenapp":
			placeholder = "粘贴含 tongyi_sso_ticket 的 Cookie"
		case "bageshuo":
			placeholder = "粘贴含 DICT_PERS 的 Cookie"
		}
		ui.Box().Style(pal.CardStyle).Children(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Text(a.Name).Style(pal.SectionTitle)
					ui.Dynamic(func() {
						logged := a.LoggedIn.Get()
						stCol := pal.TextMute
						stBg := pal.TrackBg
						if logged {
							stCol = pal.Success
							stBg = pal.SuccessBg
						}
						ui.Box().Style(s.Of(s.PaddingX(8), s.PaddingY(2), s.Radius(6), s.Background(stBg))).Children(func() {
							ui.Text(a.Status.Get()).Style(s.Of(s.FontSize(11.5), s.FontWeight(s.Semibold), s.TextColor(stCol)))
						})
					})
				})
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Align(s.Center))).Children(func() {
					ui.TextInput(a.Cookie).Placeholder(placeholder).Password(true).Style(s.Of(s.Grow(1), s.MinWidth(0), pal.InputStyle))
					ui.Button("保存 Cookie").Style(s.Of(s.NoShrink(true), pal.BtnStyle)).OnClick(func() {
						if state.OnSaveCookie != nil {
							state.OnSaveCookie(a.ID, a.Cookie.Peek())
						}
					})
					ui.Button("WebView 登录").Style(s.Of(s.NoShrink(true), pal.PrimaryBtnStyle)).OnClick(func() {
						if state.OnOpenWebLogin != nil {
							state.OnOpenWebLogin(a)
						}
					})
				})
			})
		})
	}
}

func formatCompareBadge(st controller.RowState, latencyMS uint64, pal settingsPalette) (string, s.Color) {
	switch st {
	case controller.RowListen:
		if latencyMS > 0 {
			return fmt.Sprintf("流式输出中 · 首字 %dms", latencyMS), pal.Accent
		}
		return "流式输出中", pal.Accent
	case controller.RowWait:
		return "收尾确认中…", pal.Warning
	case controller.RowFinal:
		return fmt.Sprintf("已完成 · %dms", latencyMS), pal.Success
	case controller.RowError:
		return "未识别 / 异常", pal.Danger
	default:
		return "已跳过", pal.TextMute
	}
}

func renderCompare(state *SettingsState, pal settingsPalette) {
	ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
		ui.Text("多通道实时流式竞速对比").Style(pal.PageTitleStyle)
		ui.Text(func() string {
			if state.Comparing.Get() {
				return "● 实时流式采集中（同一 16kHz 音频流扇出）"
			}
			return "就绪 · 对比首字流式响应、动态修正与终态延迟"
		}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(pal.Accent)))
	})

	ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
		ui.Button("开始对比").
			Style(pal.PrimaryBtnStyle).
			OnClick(func() {
				state.Comparing.Set(true)
				if state.OnStartCompare != nil {
					state.OnStartCompare()
				}
			})
		ui.Button("停止").Style(pal.BtnStyle).OnClick(func() {
			state.Comparing.Set(false)
			if state.OnStopCompare != nil {
				state.OnStopCompare()
			}
		})
	})

	rows := state.CompareRows.Get()
	if len(rows) == 0 {
		ui.Box().Style(pal.CardStyle).Children(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(4))).Children(func() {
				ui.Text("点击「开始对比」并发评测多路识别引擎").Style(pal.SectionTitle)
				ui.Text("同一段 16kHz 语音将同步扇出至已选通道，实时展示首字响应与终态延迟。").Style(pal.MutedStyle)
			})
		})
		return
	}

	ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Grow(1))).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
			for _, r := range rows {
				rowData := r
				badgeTxt, badgeCol := formatCompareBadge(rowData.State, rowData.LatencyMS, pal)
				lat := rowData.LatencyMS
				st := rowData.State

				ui.Box().
					Style(s.Of(
						s.Width(s.Fill),
						s.PaddingX(14),
						s.PaddingY(11),
						s.Radius(10),
						s.Background(pal.CardBg),
						s.BorderWidth(1),
						s.BorderColor(pal.Border),
					)).
					Children(func() {
						ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(6))).Children(func() {
							ui.Row().Style(s.Of(s.Width(s.Fill), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
								ui.Row().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(8), s.Align(s.Center))).Children(func() {
									ui.Text(rowData.Name).Style(s.Of(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain), s.SingleLine(true)))
									if rowData.ProviderID != "" && rowData.ProviderID != rowData.Name {
										ui.Text(rowData.ProviderID).Style(s.Of(s.FontSize(11.5), s.TextColor(pal.TextMute), s.SingleLine(true)))
									}
								})
								ui.Row().Style(s.Of(s.NoShrink(true), s.Gap(10), s.Align(s.Center))).Children(func() {
									ui.Box().Style(s.Of(s.Width(96), s.Height(7))).Draw(func(p *ui.Painter, br ui.Rect) {
										p.Fill(br, pal.TrackBg, 3.5)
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
										barCol := pal.Success
										if st == controller.RowListen {
											barCol = pal.Accent
										} else if lat > 200 {
											barCol = pal.Warning
										}
										p.Fill(ui.Rect{X: br.X, Y: br.Y, W: br.W * frac, H: br.H}, barCol, 3.5)
									})
									ui.Text(badgeTxt).Style(s.Of(s.FontSize(11.5), s.FontWeight(s.Semibold), s.FontFeatures("tnum"), s.TextColor(badgeCol), s.SingleLine(true)))
								})
							})

							transcript := rowData.Text
							txtCol := pal.TextMain
							if rowData.Err != "" {
								transcript = "错误：" + rowData.Err
								txtCol = pal.Danger
							} else if transcript == "" {
								transcript = "正在推送 16kHz 语音流，等待首个流式分片..."
								txtCol = pal.TextMute
							} else if rowData.State == controller.RowListen {
								transcript = FormatStreamingPreview(transcript, true, true, 72)
							} else {
								transcript = FormatStreamingPreview(transcript, false, false, 76)
							}
							ui.Text(transcript).Style(s.Of(s.FontSize(13), s.LineHeight(1.4), s.MaxLines(2), s.TextColor(txtCol)))
						})
					})
			}
		})
	})
}

func renderJev(state *SettingsState, pal settingsPalette) {
	ui.Text("Jev 智能择优").Style(pal.PageTitleStyle)
	ui.Box().Style(pal.CardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
			themedSwitchDesc(state.JevEnabled, "启用 Jev 多通道自动择优上屏", "多路候选达到定稿比例后自动仲裁最优结果，无需手动挑行。", pal, func(bool) { state.notifySync() })
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Text("达标后宽限等待").Style(pal.BodyStyle)
				ui.Box().Style(pal.TnumBadgeStyle).Children(func() {
					ui.Text(func() string {
						return fmt.Sprintf("%.0f ms", state.JevWaitMS.Get())
					}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.FontFeatures("tnum"), s.TextColor(pal.NavActiveText)))
				})
			})
			watchFloatDebounced(state.JevWaitMS, 200*time.Millisecond, func(float64) { state.notifySync() })
			ui.Slider(state.JevWaitMS, 500, 5000)
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween))).Children(func() {
				ui.Text("500 ms").Style(s.Of(s.FontSize(11), s.FontFeatures("tnum"), s.TextColor(pal.TextMute)))
				ui.Text("5000 ms").Style(s.Of(s.FontSize(11), s.FontFeatures("tnum"), s.TextColor(pal.TextMute)))
			})
			curTh := state.JevThreshold.Get()
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
				ui.Text("触发比例：").Style(pal.BodyStyle)
				for _, opt := range []struct{ id, label string }{
					{"half", "1/2 定稿"},
					{"twoThirds", "2/3 定稿"},
					{"all", "全部定稿"},
				} {
					o := opt
					bst := pal.BtnStyle
					if curTh == o.id {
						bst = pal.PrimaryBtnStyle
					}
					ui.Button(o.label).Style(bst).OnClick(func() {
						state.JevThreshold.Set(o.id)
						state.notifySync()
					})
				}
				ui.Button("保存 Jev 设置").Style(pal.BtnStyle).OnClick(func() { state.notifySync() })
			})
			thDesc := "三分之二通道定稿后开始宽限倒计时，兼顾速度与准确率（推荐）。"
			switch curTh {
			case "half":
				thDesc = "半数通道定稿后立即开始宽限倒计时，上屏响应最快。"
			case "all":
				thDesc = "等待全部通道定稿后再择优，准确度最高但等待稍长。"
			}
			ui.Text(thDesc).Style(pal.MutedStyle)
		})
	})
}

func renderHotkeys(state *SettingsState, pal settingsPalette) {
	ui.Text("全局快捷键配置").Style(pal.PageTitleStyle)
	recMode := state.RecordingHotkey.Get()

	holdCardStyle := pal.CardStyle
	if recMode == "hold" {
		holdCardStyle = s.Of(pal.CardStyle, s.BorderColor(pal.Accent))
	}
	ui.Box().Style(holdCardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Row().Style(s.Of(s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
					if recMode == "hold" {
						ui.Text("长按说话：请按下组合键或功能键…（Esc 取消）").Style(s.Of(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(pal.Accent)))
					} else {
						ui.Text("长按说话（按住录音，松手识别）").Style(pal.SectionTitle)
						ui.Box().Style(pal.KeycapStyle).Children(func() {
							ui.Text(func() string { return state.HoldKeyName.Get() }).
								Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain), s.SingleLine(true)))
						})
					}
				})

				if recMode == "hold" {
					ui.Button("取消录制").Style(pal.BtnStyle).OnClick(func() {
						state.RecordingHotkey.Set("")
						if state.OnCancelRecordHotkey != nil {
							state.OnCancelRecordHotkey()
						}
					})
				} else {
					ui.Button("录制自定义组合").Style(pal.BtnStyle).OnClick(func() {
						state.RecordingHotkey.Set("hold")
						if state.OnStartRecordHotkey != nil {
							state.OnStartRecordHotkey(true)
						}
					})
				}
			})

			curHoldID := strings.ToLower(state.HoldKeyID.Get())
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.GapX(6), s.GapY(6))).Children(func() {
				for _, hk := range state.AvailableHoldKeys {
					k := hk
					bst := pal.BtnStyle
					kLow := strings.ToLower(k.ID)
					if curHoldID == kLow || (curHoldID == "rightalt" && kLow == "ralt") || (curHoldID == "ralt" && kLow == "rightalt") || (curHoldID == "leftalt" && kLow == "lalt") || (curHoldID == "lalt" && kLow == "leftalt") || (curHoldID == "rightctrl" && kLow == "rctrl") || (curHoldID == "rctrl" && kLow == "rightctrl") || (curHoldID == "rightcmd" && kLow == "rcmd") || (curHoldID == "rcmd" && kLow == "rightcmd") || (curHoldID == "rightshift" && kLow == "rshift") || (curHoldID == "rshift" && kLow == "rightshift") {
						bst = pal.PrimaryBtnStyle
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

	tapCardStyle := pal.CardStyle
	if recMode == "tap" {
		tapCardStyle = s.Of(pal.CardStyle, s.BorderColor(pal.Accent))
	}
	ui.Box().Style(tapCardStyle).Children(func() {
		ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(10), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
			ui.Column().Style(s.Of(s.Grow(1), s.MinWidth(0), s.Gap(4))).Children(func() {
				ui.Row().Style(s.Of(s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
					if recMode == "tap" {
						ui.Text("点按开关：请按下单个修饰键或组合键…（Esc 取消）").Style(s.Of(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(pal.Accent)))
					} else {
						ui.Text("点按开关（点按开始，停顿或再点结束）").Style(pal.SectionTitle)
						ui.Box().Style(pal.KeycapStyle).Children(func() {
							ui.Text(func() string { return state.TapKeyName.Get() }).
								Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain), s.SingleLine(true)))
						})
					}
				})
				ui.Text("支持区分左右 Ctrl / Alt / Shift / Win(⌘) 单键点按或修饰键组合").Style(pal.MutedStyle)
			})

			if recMode == "tap" {
				ui.Button("取消录制").Style(s.Of(s.NoShrink(true), pal.BtnStyle)).OnClick(func() {
					state.RecordingHotkey.Set("")
					if state.OnCancelRecordHotkey != nil {
						state.OnCancelRecordHotkey()
					}
				})
			} else {
				ui.Button("录制点按快捷键").
					Style(s.Of(s.NoShrink(true), pal.PrimaryBtnStyle)).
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

func renderAudio(state *SettingsState, pal settingsPalette) {
	ui.Text("音频与麦克风").Style(pal.PageTitleStyle)
	ui.Box().Style(pal.CardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(10))).Children(func() {
			curMicID := state.SelectedMicID.Get()
			mics := state.AvailableMics.Get()
			activeName, _, activeIsVirtual := resolveActiveMicInfo(mics, curMicID)

			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				label := "当前麦克风：" + activeName
				if curMicID == "" && !strings.Contains(activeName, "智能避开") {
					label = "当前麦克风：系统默认（" + activeName + "）"
				}
				ui.Text(label).Style(s.Of(s.Grow(1), s.MinWidth(0), pal.SectionTitle))
				ui.Button("刷新设备").Style(s.Of(s.NoShrink(true), pal.BtnStyle)).OnClick(func() {
					if state.OnRefreshMics != nil {
						state.OnRefreshMics()
					}
				})
			})

			if activeIsVirtual {
				ui.Box().
					Style(s.Of(
						s.Width(s.Fill),
						s.Padding(10),
						s.Radius(8),
						s.Background(pal.WarnBg),
						s.BorderWidth(1),
						s.BorderColor(pal.WarnBorder),
					)).
					Children(func() {
						ui.Text("⚠ 检测到当前选择了虚拟回环线缆（如 CABLE Output / VB-Audio）。若未主动向该线缆路由音频，录音将为纯静音，请切换至物理/无线麦克风或选回「系统默认（智能优选）」。").
							Style(s.Of(s.FontSize(12), s.LineHeight(1.4), s.FontWeight(s.Medium), s.TextColor(pal.WarnText)))
					})
			}

			ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Height(148))).Children(func() {
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(6))).Children(func() {
					defStyle := s.Of(s.Width(s.Fill), s.Justify(s.Start), s.TextAlign(s.Start), pal.BtnStyle)
					if curMicID == "" {
						defStyle = s.Of(s.Width(s.Fill), s.Justify(s.Start), s.TextAlign(s.Start), pal.PrimaryBtnStyle)
					}
					defLabel := "系统默认（智能自动避开虚拟静音线缆）"
					if len(mics) == 0 {
						ui.Text("未检测到额外录音设备，插入麦克风后可点击「刷新设备」").Style(pal.MutedStyle)
					}
					for _, d := range mics {
						if d.IsDefault && !audio.IsVirtualLoopbackName(d.Name) {
							defLabel = "系统默认（" + d.Name + "）"
							break
						}
					}
					ui.Button(defLabel).Style(defStyle).OnClick(func() {
						state.SelectedMicID.Set("")
						state.SelectedMic.Set("系统默认麦克风")
						if state.OnSelectMic != nil {
							state.OnSelectMic("", "系统默认麦克风")
						} else {
							state.notifySync()
						}
					})

					for _, d := range mics {
						dev := d
						var tags []string
						if dev.IsDefault {
							tags = append(tags, "系统默认")
						}
						if audio.IsVirtualLoopbackName(dev.Name) {
							tags = append(tags, "⚠ 虚拟线缆")
						}
						rowLabel := dev.Name
						if len(tags) > 0 {
							rowLabel += "  [" + strings.Join(tags, " · ") + "]"
						}
						bst := s.Of(s.Width(s.Fill), s.Justify(s.Start), s.TextAlign(s.Start), pal.BtnStyle)
						if curMicID == dev.ID {
							bst = s.Of(s.Width(s.Fill), s.Justify(s.Start), s.TextAlign(s.Start), pal.PrimaryBtnStyle)
						}
						ui.Button(rowLabel).Style(bst).OnClick(func() {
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
			})

			renderMeterBars(state.MicLevel, pal.TrackBg)

			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				themedSwitch(state.SoundEnabled, "播放开始 / 处理 / 错误提示音", pal, func(bool) { state.notifySync() })
				ui.Button("试听提示音").Style(pal.BtnStyle).OnClick(func() {
					if state.OnPreviewSound != nil {
						state.OnPreviewSound()
					}
				})
			})
			themedSwitchDesc(state.VolumeDucking, "录音期间平滑压低系统音量", "说话时自动降低音乐或视频音量，录音结束后平滑恢复。", pal, func(bool) { state.notifySync() })
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
					ui.Text("压低幅度").Style(pal.BodyStyle)
					ui.Box().Style(pal.TnumBadgeStyle).Children(func() {
						ui.Text(func() string {
							return fmt.Sprintf("%.0f%%", state.VolumeReduction.Get())
						}).Style(s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.FontFeatures("tnum"), s.TextColor(pal.NavActiveText)))
					})
				})
				ui.Button("保存音频设置").Style(pal.BtnStyle).OnClick(func() { state.notifySync() })
			})
			watchFloatDebounced(state.VolumeReduction, 200*time.Millisecond, func(float64) { state.notifySync() })
			ui.Slider(state.VolumeReduction, 20, 100)
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(6))).Children(func() {
				ui.Text("云端声纹脱敏（语音隐私保护）").Style(pal.BodyStyle)
				ui.Text("仅对发往云端 ASR 的音频做每次会话随机化同向音高+McAdams 共振峰变换，保护声纹且不影响语义精度；本地离线引擎与本机原文记录不受影响。").Style(pal.MutedStyle)
				ui.Dynamic(func() {
					curMode := state.VoicePrivacyMode.Get()
					opts := []struct {
						id    string
						label string
					}{
						{settings.VoicePrivacyOff, "关闭（原声）"},
						{settings.VoicePrivacyStandard, "标准脱敏（推荐）"},
						{settings.VoicePrivacyStrong, "强力脱敏"},
					}
					ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8))).Children(func() {
						for _, opt := range opts {
							o := opt
							st := pal.BtnStyle
							if curMode == o.id {
								st = pal.PrimaryBtnStyle
							}
							ui.Button(o.label).Style(st).OnClick(func() {
								state.VoicePrivacyMode.Set(o.id)
								state.notifySync()
							})
						}
					})
				})
			})
		})
	})
}

func renderMeterBars(levelSig *ui.Signal[float32], trackBg s.Color) {
	ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(22))).Draw(func(p *ui.Painter, r ui.Rect) {
		level := levelSig.Peek()
		const bars = 20
		gap := float32(4)
		barW := (r.W - float32(bars-1)*gap) / float32(bars)
		active := int(level * float32(bars))
		for i := range bars {
			bx := r.X + float32(i)*(barW+gap)
			c := trackBg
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

func renderOutput(state *SettingsState, pal settingsPalette) {
	ui.Text("文本输出与后处理").Style(pal.PageTitleStyle)
	ui.Box().Style(pal.CardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
			themedSwitchDesc(state.PasteFallback, "切窗后仍强制粘贴", "关闭时若识别收尾期间切换了窗口，会先在 HUD 保留待确认条防止错贴。", pal, func(bool) { state.notifySync() })
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			themedSwitchDesc(state.StripPunctuation, "去除句末标点", "自动清理句尾的句号、问号等标点，适合搜索框或命令输入。", pal, func(bool) { state.notifySync() })
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			themedSwitchDesc(state.AddTrailing, "补充尾随空格", "在英文或句末自动追加一个空格，方便连续口述衔接。", pal, func(bool) { state.notifySync() })
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(6))).Children(func() {
				ui.Text("焦点变更处理（说话中切换窗口或光标时）").Style(pal.BodyStyle)
				ui.Text("选择是否需要二次确认：选「直接丢弃」可关闭二次确认并自动放弃未注入文本，不阻塞下次说话。").Style(pal.MutedStyle)
				ui.Dynamic(func() {
					curAct := state.FocusChangeAction.Get()
					opts := []struct {
						id    string
						label string
					}{
						{settings.FocusChangeConfirm, "二次确认（默认）"},
						{settings.FocusChangeDiscard, "直接丢弃"},
						{settings.FocusChangePaste, "直接粘贴"},
					}
					ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8))).Children(func() {
						for _, opt := range opts {
							o := opt
							st := pal.BtnStyle
							if curAct == o.id {
								st = pal.PrimaryBtnStyle
							}
							ui.Button(o.label).Style(st).OnClick(func() {
								state.FocusChangeAction.Set(o.id)
								state.notifySync()
							})
						}
					})
				})
			})
			ui.Row().Style(s.Of(s.PaddingTop(4), s.Gap(8))).Children(func() {
				ui.Button("保存输出设置").Style(pal.PrimaryBtnStyle).OnClick(func() { state.notifySync() })
			})
		})
	})
}

func formatDurationCompact(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	min := sec / 60
	remSec := sec % 60
	if min < 60 {
		return fmt.Sprintf("%dm%02ds", min, remSec)
	}
	return fmt.Sprintf("%dh%02dm", min/60, min%60)
}

func renderStatsKPICard(title, value, sub string, pal settingsPalette) {
	ui.Box().Style(s.Of(s.Grow(1), s.MinWidth(120), s.Padding(12), s.Radius(10), s.Background(pal.CardBg), s.BorderWidth(1), s.BorderColor(pal.Border))).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(4))).Children(func() {
			ui.Text(title).Style(s.Of(s.FontSize(11), s.TextColor(pal.TextMute)))
			ui.Text(value).Style(s.Of(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(pal.TextMain)))
			ui.Text(sub).Style(s.Of(s.FontSize(11), s.TextColor(pal.TextMute)))
		})
	})
}

func renderStats(state *SettingsState, pal settingsPalette) {
	ui.Text("语音统计与历史记录").Style(pal.PageTitleStyle)
	ui.Dynamic(func() {
		sum := state.StatsSummary.Get()
		period := state.StatsPeriod.Get()
		recs := state.HistoryRecords.Get()

		// Period & action toolbar
		ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
			ui.Row().Style(s.Of(s.Gap(6))).Children(func() {
				periods := []struct{ id, label string }{
					{"today", "今日"},
					{"7d", "近 7 天"},
					{"30d", "近 30 天"},
					{"all", "全部"},
				}
				for _, p := range periods {
					pid := p.id
					st := pal.BtnStyle
					if period == pid {
						st = pal.PrimaryBtnStyle
					}
					ui.Button(p.label).Style(st).OnClick(func() {
						state.StatsPeriod.Set(pid)
						if state.OnRefreshStats != nil {
							state.OnRefreshStats(pid)
						}
					})
				}
			})
			ui.Row().Style(s.Of(s.Gap(6))).Children(func() {
				ui.Button("刷新").Style(pal.BtnStyle).OnClick(func() {
					if state.OnRefreshStats != nil {
						state.OnRefreshStats(state.StatsPeriod.Peek())
					}
				})
				ui.Button("清空原文历史").Style(pal.DangerBtnStyle).OnClick(func() {
					if state.OnClearHistory != nil {
						state.OnClearHistory(false)
					}
				})
			})
		})

		// 4-card KPI row
		ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(10))).Children(func() {
			renderStatsKPICard(
				"周期字数",
				fmt.Sprintf("%d 字", sum.Chars),
				fmt.Sprintf("今日 %d 字 · %d 句", sum.Today.Chars, sum.Today.Utterances),
				pal,
			)
			renderStatsKPICard(
				"说话时长",
				formatDurationCompact(sum.DurationMS),
				fmt.Sprintf("共 %d 句（取消 %d / 丢弃 %d）", sum.Utterances, sum.Cancelled, sum.Discarded),
				pal,
			)
			renderStatsKPICard(
				"平均语速",
				fmt.Sprintf("%.0f 字/分", sum.CharsPerMin),
				fmt.Sprintf("约 %.0f WPM · 连续 %d 天", sum.WordsPerMin, sum.StreakDays),
				pal,
			)
			renderStatsKPICard(
				"预计节省",
				fmt.Sprintf("%.1f 分钟", sum.SavedMinutes),
				fmt.Sprintf("成功率 %.0f%%", sum.ReliabilityRate*100),
				pal,
			)
		})

		// Privacy & history retention setting
		ui.Box().Style(pal.CardStyle).Children(func() {
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
				ui.Box().Style(s.Of(s.Grow(1), s.MinWidth(0))).Children(func() {
					themedSwitchDesc(state.HistoryEnabled, "保存识别原文到历史日志", "关闭时仅记录字数、时长、通道与目标应用统计，不落盘具体文本内容。", pal)
				})
				ui.Button("保存隐私设置").Style(s.Of(s.NoShrink(true), pal.BtnStyle)).OnClick(func() {
					state.notifySync()
				})
			})
		})

		// Provider & App breakdown
		if len(sum.ByProvider) > 0 || len(sum.ByApp) > 0 {
			ui.Box().Style(pal.CardStyle).Children(func() {
				ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
					ui.Text("通道与应用分布").Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(pal.TextMain)))
					for i, ps := range sum.ByProvider {
						if i >= 5 {
							break
						}
						ui.Text(fmt.Sprintf("通道 %s：%d 句 · %d 字 · 平均延迟 %dms", ps.Provider, ps.Committed, ps.Chars, ps.AvgLatencyMS)).Style(pal.MutedStyle)
					}
					for i, as := range sum.ByApp {
						if i >= 5 {
							break
						}
						ui.Text(fmt.Sprintf("应用 %s：%d 句 · %d 字", as.TargetApp, as.Committed, as.Chars)).Style(pal.MutedStyle)
					}
				})
			})
		}

		// Recent utterances list
		ui.Box().Style(pal.CardStyle).Children(func() {
			ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(8))).Children(func() {
				ui.Text(fmt.Sprintf("最近语音记录（共保留 %d 条）", sum.RetainedHistory)).Style(s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(pal.TextMain)))
				if len(recs) == 0 {
					ui.Text("暂无记录，完成一次语音输入后将自动统计并显示在这里。").Style(pal.MutedStyle)
				} else {
					for i, r := range recs {
						if i >= 20 {
							break
						}
						ts := time.UnixMilli(r.CreatedAtMS).Local().Format("01-02 15:04:05")
						preview := strings.TrimSpace(r.Text)
						if preview == "" {
							preview = fmt.Sprintf("[%s · %d 字]", r.Status, r.CharCount)
						} else if len([]rune(preview)) > 48 {
							preview = string([]rune(preview)[:48]) + "…"
						}
						meta := fmt.Sprintf("%s · %s · %s · %s", ts, r.Status, r.Provider, formatDurationCompact(r.DurationMS))
						if r.TargetApp != "" {
							meta += " · " + r.TargetApp
						}
						ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(2))).Children(func() {
							ui.Text(preview).Style(pal.BodyStyle)
							ui.Text(meta).Style(s.Of(s.FontSize(11), s.TextColor(pal.TextMute)))
						})
						if i+1 < len(recs) && i+1 < 20 {
							ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
						}
					}
				}
			})
		})
	})
}

func renderGeneral(state *SettingsState, pal settingsPalette) {
	ui.Text("通用设置").Style(pal.PageTitleStyle)
	ui.Box().Style(pal.CardStyle).Children(func() {
		ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
			themedSwitch(state.OpenAtLogin, "开机自动启动", pal, func(v bool) {
				if state.OnOpenAtLoginChanged != nil {
					state.OnOpenAtLoginChanged(v)
				} else {
					state.notifySync()
				}
			})
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			themedSwitchDesc(state.AlwaysShowFloat, "常驻桌面悬浮胶囊", "空闲时保持极简可拖拽悬浮胶囊（不抢光标），点击直接开录，随时点 × 可隐藏。", pal, func(v bool) {
				if state.OnAlwaysShowFloatChanged != nil {
					state.OnAlwaysShowFloatChanged(v)
				} else {
					state.notifySync()
				}
			})
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			theme := state.Theme.Get()
			themeLabels := map[string]string{"system": "跟随系统", "light": "浅色", "dark": "深色"}
			ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Align(s.Center))).Children(func() {
				ui.Text("外观主题：").Style(pal.BodyStyle)
				for _, th := range []string{"system", "light", "dark"} {
					themeID := th
					st := pal.BtnStyle
					if theme == themeID {
						st = pal.PrimaryBtnStyle
					}
					ui.Button(themeLabels[themeID]).Style(st).OnClick(func() {
						state.Theme.Set(themeID)
						if state.OnThemeChanged != nil {
							state.OnThemeChanged(themeID)
						}
					})
				}
			})
			ui.Box().Style(s.Of(s.Width(s.Fill), s.Height(1), s.Background(pal.Border)))
			ui.Dynamic(func() {
				granted := state.PermGranted.Get()
				dotCol := pal.Warning
				statusTxt := "权限状态：待授权（全局快捷键或麦克风未就绪）"
				if granted {
					dotCol = pal.Success
					statusTxt = "权限状态：全局快捷键与音频采集已授权"
				}
				ui.Row().Style(s.Of(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.Justify(s.SpaceBetween), s.Align(s.Center))).Children(func() {
					ui.Row().Style(s.Of(s.Gap(8), s.Align(s.Center))).Children(func() {
						ui.Box().Style(s.Of(s.Width(8), s.Height(8), s.NoShrink(true), s.Radius(4), s.Background(dotCol)))
						ui.Text(statusTxt).Style(pal.MutedStyle)
					})
					if !granted {
						ui.Row().Style(s.Of(s.NoShrink(true), s.Gap(6), s.Align(s.Center))).Children(func() {
							ui.Button("前往系统设置授权").Style(pal.PrimaryBtnStyle).OnClick(func() {
								if state.OnRequestPermission != nil {
									state.OnRequestPermission()
								}
							})
							ui.Button("重新检测").Style(pal.BtnStyle).OnClick(func() {
								if state.OnCheckPermission != nil {
									state.OnCheckPermission()
								} else if state.OnRequestPermission != nil {
									state.OnRequestPermission()
								}
							})
						})
					}
				})
			})
		})
	})
}

func deepLinkConfirmViewWithPalette(manifest *vktypes.PluginManifest, pal settingsPalette, onApprove, onDeny func()) func() {
	return func() {
		hasPerms := manifest != nil && len(manifest.Permissions) > 0
		borderCol := pal.WarnBorder
		titleCol := pal.Warning
		if hasPerms {
			borderCol = pal.DangerBorder
			titleCol = pal.Danger
		}
		ui.Box().
			Style(s.Of(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Padding(20),
				s.Radius(14),
				s.Background(pal.CardBg),
				s.BorderWidth(1),
				s.BorderColor(borderCol),
			)).
			Children(func() {
				ui.ScrollView().Style(s.Of(s.Width(s.Fill), s.Height(s.Fill))).Children(func() {
					ui.Column().Style(s.Of(s.Width(s.Fill), s.Gap(12))).Children(func() {
						ui.Text("确认安装外部插件").Style(s.Of(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(titleCol)))
						ui.Text("所有插件均运行在 64MiB 内存受限的 WASM 沙盒内，默认拦截私网访问。").Style(pal.MutedStyle)
						if manifest != nil {
							ui.Text(fmt.Sprintf("%s (%s) v%s", manifest.Name, manifest.ID, manifest.Version)).Style(s.Of(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(pal.TextMain)))
							if manifest.SourceURL != "" {
								ui.Text("来源：" + manifest.SourceURL).Style(pal.MutedStyle)
							}
							if len(manifest.Permissions) == 0 {
								ui.Text("此插件未申请额外敏感权限").Style(pal.MutedStyle)
							} else {
								ui.Text("申请的权限：").Style(pal.SectionTitle)
								for _, perm := range manifest.Permissions {
									ui.Text(fmt.Sprintf("• [%s] %s — %s", perm.Kind, perm.Target, perm.Reason)).Style(pal.BodyStyle)
								}
							}
						}
						ui.Row().Style(s.Gap(10)).Children(func() {
							ui.Button("拒绝").Style(pal.BtnStyle).OnClick(func() {
								if onDeny != nil {
									onDeny()
								}
							})
							ui.Button("信任并安装").
								Style(pal.PrimaryBtnStyle).
								OnClick(func() {
									if onApprove != nil {
										onApprove()
									}
								})
						})
					})
				})
			})
	}
}

// DeepLinkConfirmView renders the mandatory permission confirmation modal for voicekey://plugin/add deep links.
func DeepLinkConfirmView(manifest *vktypes.PluginManifest, onApprove, onDeny func()) func() {
	return deepLinkConfirmViewWithPalette(manifest, resolveSettingsPalette("system"), onApprove, onDeny)
}
