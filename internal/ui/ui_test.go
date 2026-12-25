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
	tr.Frame()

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
