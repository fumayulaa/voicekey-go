package ui

import (
	"testing"

	mygoui "github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestHudViewNoUntrackedReads(t *testing.T) {
	st := NewHudState()
	st.Recording.Set(true)
	st.Level.Set(0.65)
	st.Text.Set("正在识别测试")

	tr := mygoui.NewTester(HudView(st), HudWidth, HudHeight)
	tr.Frame()
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("HudView had untracked signal reads: %v", got)
	}
	if _, ok := tr.Find("正在识别测试"); !ok {
		t.Fatal("expected transcript preview text in HudView")
	}
}

func TestHudViewPendingConfirmDisplaysFullTranscriptAndClickableActions(t *testing.T) {
	st := NewHudState()
	confirmed := 0
	dismissed := 0
	st.OnConfirmPending = func() { confirmed++ }
	st.OnDismissPending = func() { dismissed++ }

	st.Apply(controller.HudSnapshot{
		Mode:           controller.ModeIdle,
		Recording:      false,
		PendingConfirm: true,
		Text:           "你好Go语言待确认全文",
		Err:            controller.FocusChangedWarning,
	})

	tr := mygoui.NewTester(HudView(st), HudWidth, HudHeight)
	tr.Frame()
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("HudView pending mode had untracked signal reads: %v", got)
	}
	// Both the warning badge AND the full pending transcript MUST be visible simultaneously!
	if _, ok := tr.Find(controller.FocusChangedWarning); !ok {
		t.Fatal("expected FocusChangedWarning badge in HudView")
	}
	if _, ok := tr.Find("你好Go语言待确认全文"); !ok {
		t.Fatal("expected full pending transcript visible in HudView (not hidden by Err)")
	}
	if err := tr.Click("确认提交"); err != nil {
		t.Fatalf("failed clicking '确认提交' button on HUD: %v", err)
	}
	if confirmed != 1 || dismissed != 0 {
		t.Fatalf("expected confirmed=1 dismissed=0, got %d/%d", confirmed, dismissed)
	}
	if err := tr.Click("丢弃"); err != nil {
		t.Fatalf("failed clicking '丢弃' button on HUD: %v", err)
	}
	if confirmed != 1 || dismissed != 1 {
		t.Fatalf("expected confirmed=1 dismissed=1, got %d/%d", confirmed, dismissed)
	}
}

func TestPickViewHeightAndSelection(t *testing.T) {
	st := NewPickState()
	st.Rows.Set([]controller.CandidateRow{
		{ProviderID: "doubao", Name: "Doubao", Text: "你好世界", State: controller.RowFinal, LatencyMS: 80},
		{ProviderID: "qwen", Name: "Qwen", Text: "你好，世界", State: controller.RowFinal, LatencyMS: 120},
	})
	st.Jev.Set(controller.JevBusy)

	chosen := -1
	h := float32(ComputePickHeight(2))
	tr := mygoui.NewTester(PickView(st, func(idx int) { chosen = idx }, nil), PickWidth, h)
	tr.Frame()
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("PickView had untracked signal reads: %v", got)
	}
	if _, ok := tr.Find("Jev 择优中..."); !ok {
		t.Fatal("expected Jev status badge in PickView")
	}
	if err := tr.Click("2. Qwen"); err != nil {
		t.Fatalf("click candidate 2 failed: %v", err)
	}
	if chosen != 1 {
		t.Fatalf("expected chosen=1, got %d", chosen)
	}
}

func TestSettingsViewNavigationAndSwitches(t *testing.T) {
	st := NewSettingsState()
	tr := mygoui.NewTester(SettingsView(st), SettingsWidth, SettingsHeight)
	tr.Frame()

	for _, tab := range []string{"向导", "插件与路由", "账号", "通道对比", "Jev 择优", "快捷键", "音频", "输出", "通用", "识别"} {
		if err := tr.Click(tab); err != nil {
			t.Fatalf("failed to click tab %q: %v", tab, err)
		}
		tr.Frame()
	}

	if err := tr.Click("音频"); err != nil {
		t.Fatal(err)
	}
	st.MicLevel.Set(0.75)
	tr.Frame()

	if err := tr.Click("通用"); err != nil {
		t.Fatal(err)
	}
	st.Theme.Set("dark")
	tr.Frame()
	for _, tab := range []string{"音频", "识别", "通道对比"} {
		if err := tr.Click(tab); err != nil {
			t.Fatal(err)
		}
		tr.Frame()
	}

	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("SettingsView had untracked signal reads: %v", got)
	}
}

func TestDeepLinkConfirmViewApproval(t *testing.T) {
	approved := false
	denied := false
	m := &vktypes.PluginManifest{
		ID:        "community.demo",
		Name:      "Demo ASR Plugin",
		Version:   "0.1.0",
		SourceURL: "https://example.com/demo.wasm",
		Permissions: []vktypes.PluginPermission{
			{Kind: "network", Target: "api.example.com", Reason: "发送音频进行识别"},
		},
	}
	tr := mygoui.NewTester(DeepLinkConfirmView(m, func() { approved = true }, func() { denied = true }), 600, 400)
	tr.Frame()
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("DeepLinkConfirmView had untracked signal reads: %v", got)
	}
	if err := tr.Click("信任并安装"); err != nil {
		t.Fatal(err)
	}
	if !approved || denied {
		t.Fatalf("expected approved=true denied=false, got %v/%v", approved, denied)
	}
}

func TestPickViewCapsHeightAndScrollsManyRows(t *testing.T) {
	if got := ComputePickHeight(8); got > PickMaxHeight {
		t.Fatalf("expected ComputePickHeight(8) <= %d, got %d", PickMaxHeight, got)
	}
	st := NewPickState()
	rows := make([]controller.CandidateRow, 8)
	for i := range rows {
		rows[i] = controller.CandidateRow{
			ProviderID: "p",
			Name:       "Channel",
			Text:       "多通道滚动回归测试文本",
			State:      controller.RowFinal,
			LatencyMS:  uint64(60 + i*10),
		}
	}
	st.Rows.Set(rows)
	tr := mygoui.NewTester(PickView(st, nil, nil), PickWidth, float32(ComputePickHeight(len(rows))))
	defer tr.Close()
	tr.Frame()
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("PickView 8-row had untracked signal reads: %v", got)
	}
}

func TestSettingsViewMinWindowSizeAllTabs(t *testing.T) {
	st := NewSettingsState()
	st.ActiveEngine.Set("all")
	st.Theme.Set("dark")
	tr := mygoui.NewTester(SettingsView(st), SettingsMinWidth, SettingsMinHeight)
	defer tr.Close()
	tr.Frame()
	for _, tab := range []string{"向导", "识别", "插件与路由", "账号", "通道对比", "Jev 择优", "快捷键", "音频", "输出", "通用"} {
		if err := tr.Click(tab); err != nil {
			t.Fatalf("min-size click tab %q failed: %v", tab, err)
		}
		tr.Frame()
	}
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("SettingsView min-size had untracked signal reads: %v", got)
	}
}

func TestSettingsThemeSystemLightDarkAndTrayTooltip(t *testing.T) {
	if got := TrayToolTip(false); got != "VoiceKey" {
		t.Fatalf("expected VoiceKey, got %q", got)
	}
	if got := TrayToolTip(true); got != "VoiceKey · 已暂停" {
		t.Fatalf("expected paused tooltip, got %q", got)
	}

	st := NewSettingsState()
	st.Theme.Set("system")
	tr := mygoui.NewTester(SettingsView(st), SettingsWidth, SettingsHeight)
	defer tr.Close()
	tr.Frame()

	for _, theme := range []string{"system", "light", "dark"} {
		st.Theme.Set(theme)
		tr.Frame()
		for _, tab := range []string{"识别", "通道对比", "Jev 择优", "账号", "快捷键", "音频", "输出", "插件与路由", "通用", "向导"} {
			if err := tr.Click(tab); err != nil {
				t.Fatalf("theme=%s click tab %q failed: %v", theme, tab, err)
			}
			tr.Frame()
		}
	}
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("SettingsView theme cycle had untracked signal reads: %v", got)
	}
}

func TestOnboardingSetupFlowAllSteps(t *testing.T) {
	st := NewSettingsState()
	st.ActivePage.Set(PageOnboarding)
	st.OnboardingStep.Set(0)
	st.PermGranted.Set(false)

	reqCount := 0
	checkCount := 0
	completed := false
	st.OnRequestPermission = func() { reqCount++ }
	st.OnCheckPermission = func() {
		checkCount++
		st.PermGranted.Set(true)
	}
	st.OnCompleteOnboarding = func() { completed = true }

	tr := mygoui.NewTester(SettingsView(st), SettingsWidth, SettingsHeight)
	defer tr.Close()
	tr.Frame()

	if err := tr.Click("前往系统设置授权"); err != nil {
		t.Fatalf("click request permission failed: %v", err)
	}
	if reqCount != 1 {
		t.Fatalf("expected reqCount=1, got %d", reqCount)
	}
	if err := tr.Click("重新检测"); err != nil {
		t.Fatalf("click recheck permission failed: %v", err)
	}
	tr.Frame()
	if checkCount != 1 || !st.PermGranted.Peek() {
		t.Fatalf("expected checkCount=1 and PermGranted=true, got %d/%v", checkCount, st.PermGranted.Peek())
	}
	if err := tr.Click("下一步：麦克风检测"); err != nil {
		t.Fatalf("advance to step 1 failed: %v", err)
	}
	st.MicLevel.Set(0.42)
	tr.Frame()
	if _, ok := tr.Find("● 已检测到声音输入，麦克风收音正常"); !ok {
		t.Fatal("expected live mic detected status text in step 1")
	}
	if err := tr.Click("下一步：试说体验"); err != nil {
		t.Fatalf("advance to step 2 failed: %v", err)
	}
	st.TryText.Set("你好，VoiceKey 试说成功")
	tr.Frame()
	if err := tr.Click("完成设置并开始使用"); err != nil {
		t.Fatalf("complete onboarding failed: %v", err)
	}
	if !completed || st.ActivePage.Peek() != PageRecognize {
		t.Fatalf("expected completed=true and PageRecognize, got %v/%v", completed, st.ActivePage.Peek())
	}
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("Onboarding flow had untracked signal reads: %v", got)
	}
}

func TestFloatPillViewInteractionsAndNoUntrackedReads(t *testing.T) {
	st := NewFloatPillState()
	st.ChannelLabel.Set("豆包语音")
	toggled := 0
	opened := 0
	st.OnToggleDictation = func() { toggled++ }
	st.OnOpenSettings = func() { opened++ }

	tr := mygoui.NewTester(FloatPillView(st), FloatPillWidth, FloatPillHeight)
	defer tr.Close()
	tr.Frame()

	if err := tr.Click("豆包语音"); err != nil {
		t.Fatalf("click float pill center failed: %v", err)
	}
	if err := tr.Click("⚙"); err != nil {
		t.Fatalf("click float pill settings failed: %v", err)
	}
	if toggled != 1 || opened != 1 {
		t.Fatalf("expected toggled=1 opened=1, got %d/%d", toggled, opened)
	}
	st.Recording.Set(true)
	tr.Frame()
	if _, ok := tr.Find("聆听中…"); !ok {
		t.Fatal("expected recording label in FloatPillView")
	}
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("FloatPillView had untracked signal reads: %v", got)
	}
}
