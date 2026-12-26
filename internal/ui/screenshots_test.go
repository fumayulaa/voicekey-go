package ui

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	mygoui "github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func compositeRoundedOnBackdrop(fg *image.RGBA, bg color.RGBA, pad int, radiusPx float64) *image.RGBA {
	b := fg.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w+pad*2, h+pad*2))
	draw.Draw(out, out.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cov := 0
			for sy := 0; sy < 4; sy++ {
				for sx := 0; sx < 4; sx++ {
					px := float64(x) + (float64(sx)+0.5)/4.0
					py := float64(y) + (float64(sy)+0.5)/4.0
					dx, dy := 0.0, 0.0
					if px < radiusPx {
						dx = radiusPx - px
					} else if px > float64(w)-radiusPx {
						dx = px - (float64(w) - radiusPx)
					}
					if py < radiusPx {
						dy = radiusPx - py
					} else if py > float64(h)-radiusPx {
						dy = py - (float64(h) - radiusPx)
					}
					if dx*dx+dy*dy <= radiusPx*radiusPx {
						cov++
					}
				}
			}
			if cov == 0 {
				continue
			}
			src := fg.RGBAAt(b.Min.X+x, b.Min.Y+y)
			if cov == 16 {
				out.SetRGBA(pad+x, pad+y, src)
			} else {
				a := uint32(cov)
				inv := 16 - a
				out.SetRGBA(pad+x, pad+y, color.RGBA{
					R: uint8((uint32(src.R)*a + uint32(bg.R)*inv) / 16),
					G: uint8((uint32(src.G)*a + uint32(bg.G)*inv) / 16),
					B: uint8((uint32(src.B)*a + uint32(bg.B)*inv) / 16),
					A: 255,
				})
			}
		}
	}
	return out
}

func renderViewRGBA(t *testing.T, view func(), w, h int, scale float32) *image.RGBA {
	t.Helper()
	tr := mygoui.NewTester(view, float32(w), float32(h))
	defer tr.Close()
	tr.SetScale(scale)
	tr.Frame()
	if got := tr.Untracked(); len(got) > 0 {
		t.Fatalf("view had untracked signal reads during render: %v", got)
	}
	img := tr.Image()
	if img == nil || img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
		t.Fatalf("empty image rendered for %dx%d", w, h)
	}
	return img
}

func TestStreamingDisplayAndGenerateUIScreenshots(t *testing.T) {
	outDir := os.Getenv("VK_SCREENSHOT_DIR")

	// 1. Floating HUD Pill — Live Streaming Dictation (流式边说边上屏 + 实时尾部窗口 + ▍光标)
	hudStream := NewHudState()
	hudStream.Apply(controller.HudSnapshot{
		Mode:          controller.ModeSingle,
		Recording:     true,
		StreamTyping:  true,
		ProviderLabel: "讯飞 Iflytek · wpgs",
		Level:         0.76,
		Text:          "正在把整套语音输入引擎迁移到纯 Go 零 CGO 原生架构并实时流式上屏",
	})
	hudStream.Phase.Set(1.15)
	img1 := compositeRoundedOnBackdrop(renderViewRGBA(t, HudView(hudStream), HudWidth, HudHeight, 2.0), color.RGBA{R: 11, G: 13, B: 20, A: 255}, 28, float64(HudCornerRadius*2))

	trHud := mygoui.NewTester(HudView(hudStream), HudWidth, HudHeight)
	trHud.Frame()
	if !trHud.HasText("正在聆听 · 流式实时上屏") {
		t.Fatal("expected streaming header status in HudView")
	}
	if !trHud.HasText("▍") {
		t.Fatal("expected live streaming cursor ▍ in HudView")
	}
	trHud.Close()

	// 2. Floating HUD Pill — Focus/Caret Changed Pending Confirmation (切窗防误删待确认态)
	hudPending := NewHudState()
	hudPending.Apply(controller.HudSnapshot{
		Mode:           controller.ModeIdle,
		Recording:      false,
		PendingConfirm: true,
		Text:           "检测到目标输入框切换，已暂停自动退格并完整保留本段听写草稿",
		Err:            controller.FocusChangedWarning,
	})
	img2 := compositeRoundedOnBackdrop(renderViewRGBA(t, HudView(hudPending), HudWidth, HudHeight, 2.0), color.RGBA{R: 11, G: 13, B: 20, A: 255}, 28, float64(HudCornerRadius*2))

	// 3. Multi-Channel Streaming Candidate Picker (PickView — 实时声波 + 多行不截断并发流式 + 多段续说)
	pickSt := NewPickState()
	pickSt.Apply(controller.PickSnapshot{
		Recording:    true,
		AutoStop:     true,
		Level:        0.74,
		HoldKeyLabel: "右 Alt",
		TapKeyLabel:  "右 Ctrl",
		Selected:     0,
		Jev:          controller.JevBusy,
		Rows: []controller.CandidateRow{
			{ProviderID: "qwen", Name: "千问 Qwen (TLS 预热直连)", Text: "纯 Go 零 CGO 桌面语音输入支持多通道独立流式并发上屏，再按右 Ctrl 可直接续说下一句而不关闭面板。", State: controller.RowFinal, LatencyMS: 68},
			{ProviderID: "doubao", Name: "豆包 Doubao (Opus VOIP)", Text: "纯 Go 零 CGO 桌面语音输入支持多通道独立流式并发上屏，再按右 Ctrl 可直接续说下一", State: controller.RowListen, LatencyMS: 82},
			{ProviderID: "iflytek", Name: "讯飞 Iflytek (wpgs 动态修正)", Text: "纯 Go 零 CGO 桌面语音输入，支持多通道独立流式并发上屏，再按右 Ctrl 续说", State: controller.RowListen, LatencyMS: 61},
			{ProviderID: "wetype", Name: "微信输入法 WeType (ECDH)", Text: "纯 Go 零 CGO 桌面语音输入支持多通道独立流式并发上屏...", State: controller.RowWait, LatencyMS: 104},
		},
	})
	pickSt.Phase.Set(1.05)
	pickH := ComputePickHeight(4)
	img3 := compositeRoundedOnBackdrop(renderViewRGBA(t, PickView(pickSt, nil, nil), PickWidth, pickH, 2.0), color.RGBA{R: 11, G: 13, B: 20, A: 255}, 28, float64(PickCornerRadius*2))

	// 4. Settings — Multi-Channel Live Streaming Race & Latency Compare (通道对比)
	setCompare := NewSettingsState()
	setCompare.ActivePage.Set(PageCompare)
	setCompare.Comparing.Set(true)
	setCompare.CompareRows.Set([]controller.CandidateRow{
		{ProviderID: "doubao", Name: "豆包 Doubao", Text: "流式语音转写延迟低至百毫秒以内，标点断句自然准确。", State: controller.RowFinal, LatencyMS: 74},
		{ProviderID: "wetype", Name: "微信输入法 WeType", Text: "流式语音转写延迟低至百毫秒以内，标点断句自然准确", State: controller.RowFinal, LatencyMS: 92},
		{ProviderID: "iflytek", Name: "讯飞 Iflytek (wpgs)", Text: "流式语音转写延迟低至百毫秒以内，标点断句正在动态修正", State: controller.RowListen, LatencyMS: 61},
		{ProviderID: "qwen", Name: "通义千问 Qwen", Text: "流式语音转写延迟低至百毫秒以内，标点断句自然准确。", State: controller.RowFinal, LatencyMS: 118},
		{ProviderID: "baidu", Name: "百度 Baidu (80B CBR)", Text: "流式语音转写延迟低至百毫秒以内，标点断句", State: controller.RowListen, LatencyMS: 135},
		{ProviderID: "sogou", Name: "搜狗 Sogou", Text: "流式语音转写延迟低至百毫秒以内...", State: controller.RowWait, LatencyMS: 164},
	})
	img4 := renderViewRGBA(t, SettingsView(setCompare), SettingsWidth, SettingsHeight, 2.0)

	trCmp := mygoui.NewTester(SettingsView(setCompare), SettingsWidth, SettingsHeight)
	trCmp.Frame()
	if !trCmp.HasText("标点断句正在动态修正") {
		t.Fatal("expected live streaming partial transcript visible in Settings Compare view")
	}
	trCmp.Close()

	// 5. Settings — Recognition Engines, Multi-Channel Selector & Stream Diff Typing Pipeline
	setRec := NewSettingsState()
	setRec.Theme.Set("dark")
	setRec.ActivePage.Set(PageRecognize)
	setRec.ActiveEngine.Set("all")
	setRec.MultiChannels.Set([]string{"doubao", "qwen", "iflytek"})
	setRec.StreamTyping.Set(true)
	setRec.LiveText.Set(true)
	setRec.SilenceStop.Set(true)
	setRec.PostSpeechSeconds.Set(1.5)
	setRec.OfflineProgress.Set(1.0)
	img5 := renderViewRGBA(t, SettingsView(setRec), SettingsWidth, SettingsHeight, 2.0)

	// 6. Settings — WASM Sandbox Plugins & Smart Failover Routing (插件与路由)
	setPlug := NewSettingsState()
	setPlug.ActivePage.Set(PagePlugins)
	setPlug.InstallQuery.Set("fumayulaa/voicekey-plugin-whisper")
	setPlug.RoutingGroup.Set("group/default")
	setPlug.Plugins.Set([]vktypes.PluginManifest{
		{
			ID:      "mock-ws-asr",
			Name:    "Mock WebSocket Streaming ASR",
			Version: "1.0.5",
			API:     "v1",
			Enabled: true,
			SHA256:  "f31cc71844318ce71ab1d7477a96fa3af42a2b68248ed37dd4d329a44fa73800",
			Net:     vktypes.NetSpec{AllowedHosts: []string{"asr.example.com"}},
		},
		{
			ID:      "sensevoice-edge",
			Name:    "SenseVoice Int8 WASM Guest",
			Version: "0.4.2",
			API:     "v1",
			Enabled: true,
			SHA256:  "9b74c9897bac770ffc029102a200c5de8844cc7129a21bb7c01f09a26e1209aa",
			Net:     vktypes.NetSpec{AllowedHosts: nil},
		},
	})
	img6 := renderViewRGBA(t, SettingsView(setPlug), SettingsWidth, SettingsHeight, 2.0)

	if outDir == "" {
		return
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shots := []struct {
		name string
		img  *image.RGBA
	}{
		{"01-hud-streaming-live.png", img1},
		{"02-hud-pending-confirm.png", img2},
		{"03-pick-multichannel-stream.png", img3},
		{"04-settings-stream-compare.png", img4},
		{"05-settings-recognize-streaming.png", img5},
		{"06-settings-plugins-routing.png", img6},
	}
	for _, sh := range shots {
		f, err := os.Create(filepath.Join(outDir, sh.name))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, sh.img); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}
}
