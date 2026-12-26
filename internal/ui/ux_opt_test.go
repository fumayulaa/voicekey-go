package ui

import (
	"testing"

	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestFloatPillHideAndProcessingAndThemeTokens(t *testing.T) {
	st := NewFloatPillState()
	if st.Processing == nil || st.Theme == nil {
		t.Fatal("expected Processing and Theme signals initialized")
	}
	hidden := false
	st.OnHide = func() { hidden = true }
	st.OnHide()
	if !hidden {
		t.Fatal("expected OnHide callback to fire")
	}
	for _, th := range []string{"system", "light", "dark"} {
		pal := overlayPaletteForTheme(th)
		if pal.Bg == (overlayPalette{}).Bg {
			t.Fatalf("empty Bg for theme %q", th)
		}
	}
}

func TestHudSnapshotProcessingPropagatesToHudState(t *testing.T) {
	st := NewHudState()
	st.Apply(controller.HudSnapshot{
		Mode:       controller.ModeSingle,
		Recording:  false,
		Processing: true,
		Text:       "测试收尾",
	})
	if !st.Processing.Peek() {
		t.Fatal("expected HudState.Processing to be true")
	}
}

func TestTrayMenuQuickActionsAndHookMissing(t *testing.T) {
	menu := BuildTrayMenu(
		"⚠ 辅助功能未授权 · 点击前往设置",
		[]vktypes.ChannelInfo{{ID: "doubao", Name: "豆包"}},
		"doubao",
		nil,
		"",
		false,
		TrayCallbacks{
			AlwaysShowFloat:      true,
			OnResetFloatPos:      func() {},
			CanCancel:            true,
			OnCancelSession:      func() {},
			LastTranscript:       "上次结果",
			OnCopyLastTranscript: func() {},
			HookMissing:          true,
			OnOpenOnboarding:     func() {},
		},
	)
	if menu == nil {
		t.Fatal("expected non-nil tray menu")
	}
	items := menu.Items()
	if len(items) == 0 {
		t.Fatal("expected tray menu items")
	}
	if items[0].Disabled {
		t.Fatal("expected top status item clickable when HookMissing && OnOpenOnboarding != nil")
	}
	foundCancel, foundReset, foundCopy := false, false, false
	for _, it := range items {
		switch it.Label {
		case "取消当前识别":
			foundCancel = true
		case "重置悬浮胶囊位置":
			foundReset = true
		case "复制上次识别结果":
			foundCopy = !it.Disabled
		}
	}
	if !foundCancel || !foundReset || !foundCopy {
		t.Fatalf("missing quick actions: cancel=%v reset=%v copy=%v", foundCancel, foundReset, foundCopy)
	}
	if got := TrayToolTipWithHook(false, false); got != "VoiceKey · ⚠ 辅助功能未授权" {
		t.Fatalf("unexpected tooltip: %q", got)
	}
}
