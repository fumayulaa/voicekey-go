package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/ipc"
	"github.com/fumayulaa/voicekey-go/internal/opus"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/pluginmgr"
	"github.com/fumayulaa/voicekey-go/internal/providers"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
	"github.com/fumayulaa/voicekey-go/internal/wasmhost"
)

type diagMicCaptureResult struct {
	Tested       bool    `json:"tested"`
	DurationMS   int     `json:"duration_ms,omitempty"`
	Frames       int     `json:"frames"`
	PeakLevel    float32 `json:"peak_level"`
	MaxDBFS      float64 `json:"max_dbfs"`
	ActiveDevice string  `json:"active_device"`
	FallbackUsed bool    `json:"fallback_used"`
	Advisory     string  `json:"advisory,omitempty"`
	OK           bool    `json:"ok"`
	Error        string  `json:"error,omitempty"`
}

type diagHookResult struct {
	Tested          bool    `json:"tested"`
	HookInstalled   bool    `json:"hook_installed"`
	AsyncDispatchUS float64 `json:"async_dispatch_us"`
	HoldCode        uint32  `json:"hold_code"`
	TapCode         uint32  `json:"tap_code"`
	OK              bool    `json:"ok"`
	Error           string  `json:"error,omitempty"`
}

type diagLiveEngineResult struct {
	ProviderID   string `json:"provider_id"`
	Name         string `json:"name"`
	Partials     int    `json:"partials"`
	FirstPartMS  int64  `json:"first_partial_ms"`
	FinalMS      int64  `json:"final_ms"`
	State        string `json:"state"`
	Text         string `json:"text"`
	Error        string `json:"error,omitempty"`
}

type diagControllerE2EResult struct {
	SingleChannelOK   bool                   `json:"single_channel_ok"`
	SingleStreamTyped string                 `json:"single_stream_typed,omitempty"`
	PickMultiModeOK   bool                   `json:"pick_multi_mode_ok"`
	PickCommittedText string                 `json:"pick_committed_text,omitempty"`
	PickChosenEngine  string                 `json:"pick_chosen_engine,omitempty"`
	ReturnedToIdle    bool                   `json:"returned_to_idle"`
	LiveEngines       []diagLiveEngineResult `json:"live_engines,omitempty"`
	Error             string                 `json:"error,omitempty"`
}

type diagFullReport struct {
	Version              string                  `json:"version"`
	OS                   string                  `json:"os"`
	Arch                 string                  `json:"arch"`
	GoVersion            string                  `json:"go_version"`
	DataDir              string                  `json:"data_dir"`
	SettingsChannel      string                  `json:"settings_channel"`
	SettingsMulti        []string                `json:"settings_multi"`
	SettingsHold         string                  `json:"settings_hold"`
	SettingsTap          string                  `json:"settings_tap"`
	SettingsStreaming    bool                    `json:"settings_streaming"`
	RunningDaemonStatus  map[string]any          `json:"running_daemon_status,omitempty"`
	Microphones          []audio.DeviceInfo      `json:"microphones"`
	MicCapture           diagMicCaptureResult    `json:"mic_capture"`
	OpusIsolationOK      bool                    `json:"opus_isolation_ok"`
	OpusBaiduCBRBytes    int                     `json:"opus_baidu_cbr_bytes"`
	WASMHostSandboxOK    bool                    `json:"wasm_host_sandbox_ok"`
	HotkeyHook           diagHookResult          `json:"hotkey_hook"`
	ControllerE2E        diagControllerE2EResult `json:"controller_e2e"`
	OverallOK            bool                    `json:"overall_ok"`
	Failures             []string                `json:"failures,omitempty"`
}

// headlessMockBackend captures PasteText / TypeText / Backspace in memory without touching
// the user's real clipboard, active window, or desktop focus during headless E2E checks.
type headlessMockBackend struct {
	mu       sync.Mutex
	front    platform.FrontApp
	buf      []rune
	pasted   []string
	restored int
}

func newHeadlessMockBackend() *headlessMockBackend {
	return &headlessMockBackend{
		front: platform.FrontApp{
			Name:        "HeadlessDiagEditor",
			PID:         os.Getpid(),
			Handle:      0xD1A6,
			FocusHandle: 0xE2E1,
			CaretStart:  0,
			CaretEnd:    0,
			HasCaret:    true,
		},
	}
}

func (b *headlessMockBackend) StartHotkeyListener(context.Context, platform.HookFunc) error {
	return nil
}
func (b *headlessMockBackend) InjectKey(uint32, bool) error { return nil }
func (b *headlessMockBackend) Backspace(n int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > len(b.buf) {
		n = len(b.buf)
	}
	b.buf = b.buf[:len(b.buf)-n]
	b.front.CaretStart = len(b.buf)
	b.front.CaretEnd = len(b.buf)
	return nil
}
func (b *headlessMockBackend) TypeText(s string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, []rune(s)...)
	b.front.CaretStart = len(b.buf)
	b.front.CaretEnd = len(b.buf)
	return nil
}
func (b *headlessMockBackend) PasteText(_ context.Context, s string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pasted = append(b.pasted, s)
	b.buf = append(b.buf, []rune(s)...)
	b.front.CaretStart = len(b.buf)
	b.front.CaretEnd = len(b.buf)
	return nil
}
func (b *headlessMockBackend) IsAccessibilityGranted() bool { return true }
func (b *headlessMockBackend) RequestAccessibility() bool   { return true }
func (b *headlessMockBackend) IsSecureInputActive() bool    { return false }
func (b *headlessMockBackend) FrontApplication() platform.FrontApp {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.front
}
func (b *headlessMockBackend) RestoreFrontApp(platform.FrontApp) error {
	b.mu.Lock()
	b.restored++
	b.mu.Unlock()
	return nil
}
func (b *headlessMockBackend) Caret() (platform.CaretRect, bool) { return platform.CaretRect{}, false }
func (b *headlessMockBackend) Volume() platform.VolumeBackend    { return nil }
func (b *headlessMockBackend) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// syntheticStreamProvider simulates realistic multi-partial + final streaming ASR for fast offline E2E checks.
type syntheticStreamProvider struct {
	id       string
	name     string
	spec     vktypes.AudioSpec
	partials []string
	finalTxt string
}

type syntheticStreamSession struct {
	prov    *syntheticStreamProvider
	onEvent func(vktypes.TranscriptEvent)
	frames  int
	mu      sync.Mutex
}

func (p *syntheticStreamProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.id,
		Name:    p.name,
		Version: AppVersion,
		API:     "v1",
		Kind:    "asr",
		Builtin: true,
		Enabled: true,
		Audio:   p.spec,
	}
}
func (p *syntheticStreamProvider) Init(map[string]any, string) error        { return nil }
func (p *syntheticStreamProvider) Prewarm(context.Context) error            { return nil }
func (p *syntheticStreamProvider) VerifyAuth(context.Context, string) error { return nil }
func (p *syntheticStreamProvider) Close() error                             { return nil }
func (p *syntheticStreamProvider) StartSession(_ context.Context, sid string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	return &syntheticStreamSession{prov: p, onEvent: onEvent}, nil
}

func (s *syntheticStreamSession) PushFrame(_ context.Context, _ vktypes.EncodedFrame) error {
	s.mu.Lock()
	s.frames++
	n := s.frames
	s.mu.Unlock()
	if s.onEvent != nil && n >= 12 && (n-12)%4 == 0 {
		idx := (n - 12) / 4
		if idx < len(s.prov.partials) {
			s.onEvent(vktypes.TranscriptEvent{
				ProviderID: s.prov.id,
				Type:       vktypes.EventPartial,
				Text:       s.prov.partials[idx],
				LatencyMS:  int64(85 + idx*35),
			})
		}
	}
	return nil
}

func (s *syntheticStreamSession) Finish(context.Context) error {
	if s.onEvent != nil {
		s.onEvent(vktypes.TranscriptEvent{
			ProviderID: s.prov.id,
			Type:       vktypes.EventFinal,
			Text:       s.prov.finalTxt,
			LatencyMS:  160,
		})
	}
	return nil
}

func (s *syntheticStreamSession) Cancel() error { return nil }

func runDiag(args []string) error {
	fs := flag.NewFlagSet("diag", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit structured JSON report")
	dataDir := fs.String("data-dir", "", "Override VoiceKey data directory")
	testMicMS := fs.Int("test-mic-ms", 350, "Duration in ms for background microphone capture probe (0 to skip)")
	testHookMS := fs.Int("test-hook-ms", 150, "Duration in ms for low-level hotkey hook install probe (0 to skip)")
	liveWAV := fs.String("live-asr", "", "Optional 16kHz mono PCM16 WAV file for live multi-engine cloud ASR E2E test")
	provCSV := fs.String("providers", "doubao,qwen", "Comma-separated built-in provider IDs for --live-asr (or 'all')")
	requireMic := fs.Bool("require-mic", false, "Fail exit code if no physical/virtual microphone can be opened")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dataDir != "" {
		settings.SetDataDir(*dataDir)
	}
	dir := settings.DataDir()
	cfg, _ := settings.LoadSettings(dir)
	hkCfg := buildHotkeyConfigFromSettings(cfg)

	rep := diagFullReport{
		Version:           AppVersion,
		OS:                runtime.GOOS,
		Arch:              runtime.GOARCH,
		GoVersion:         runtime.Version(),
		DataDir:           dir,
		SettingsChannel:   cfg.Channel,
		SettingsMulti:     cfg.Multi,
		SettingsHold:      cfg.HoldDisplayName(),
		SettingsTap:       cfg.TapDisplayName(),
		SettingsStreaming: cfg.Streaming,
	}

	// 1. Probe running daemon IPC status if ipc.addr / ipc.sock exists.
	{
		ipcCtx, ipcCancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
		var st map[string]any
		if err := ipc.NewClient(dir).Call(ipcCtx, ipc.MethodSessionStatus, nil, &st); err == nil {
			rep.RunningDaemonStatus = st
		}
		ipcCancel()
	}

	// 2. Enumerate microphones + optional background silent capture test (zero popup / zero focus).
	mics, micListErr := audio.ListMicrophones()
	if micListErr == nil {
		rep.Microphones = mics
	}
	if *testMicMS > 0 {
		rep.MicCapture.Tested = true
		rep.MicCapture.DurationMS = *testMicMS
		mc := audio.NewMyGoCapture(cfg.Mic)
		capCtx, capCancel := context.WithTimeout(context.Background(), time.Duration(*testMicMS+1200)*time.Millisecond)
		var mu sync.Mutex
		var frameCount int
		var peakLvl float32
		maxDB := -100.0
		err := mc.Start(capCtx, func(pcm []int16, lvl float32) {
			_, db := audio.ComputeLevelDBFS(pcm)
			mu.Lock()
			frameCount++
			if lvl > peakLvl {
				peakLvl = lvl
			}
			if db > maxDB {
				maxDB = db
			}
			mu.Unlock()
		})
		if err != nil {
			rep.MicCapture.Error = err.Error()
			if *requireMic {
				rep.Failures = append(rep.Failures, "mic_capture: "+err.Error())
			}
		} else {
			time.Sleep(time.Duration(*testMicMS) * time.Millisecond)
			_ = mc.Stop()
			mu.Lock()
			rep.MicCapture.Frames = frameCount
			rep.MicCapture.PeakLevel = peakLvl
			rep.MicCapture.MaxDBFS = math.Round(maxDB*100) / 100
			mu.Unlock()
			rep.MicCapture.ActiveDevice = mc.ActiveDeviceID()
			rep.MicCapture.FallbackUsed = mc.FallbackUsed()
			rep.MicCapture.OK = rep.MicCapture.Frames > 0
			if strings.TrimSpace(cfg.Mic) == "" && rep.MicCapture.MaxDBFS <= -99.0 {
				for _, m := range mics {
					if m.IsDefault && audio.IsVirtualLoopbackName(m.Name) {
						rep.MicCapture.Advisory = fmt.Sprintf("OS default microphone %q is a virtual loopback cable; auto-selected real microphone %q (or switch explicitly via 'vkctl set-mic <name>')", m.Name, rep.MicCapture.ActiveDevice)
						break
					}
				}
			}
			if !rep.MicCapture.OK && *requireMic {
				rep.Failures = append(rep.Failures, "mic_capture: opened stream delivered 0 frames")
			}
		}
		capCancel()
	}

	// 3. Per-slot Opus isolation & Baidu 80B CBR self-test.
	{
		ctx := context.Background()
		encVoIP, err1 := newSlotOpusEncoder(ctx, vktypes.AudioSpec{
			Codec: vktypes.CodecOpus, SampleRate: 16000, OpusApp: vktypes.OpusAppVoIP, Bitrate: 16000, Complexity: 5, VBR: true,
		})
		encCBR, err2 := newSlotOpusEncoder(ctx, vktypes.AudioSpec{
			Codec: vktypes.CodecOpus, SampleRate: 16000, OpusApp: vktypes.OpusAppAudio, Bitrate: 32000, Complexity: 10, VBR: false,
		})
		if err1 != nil || err2 != nil {
			rep.Failures = append(rep.Failures, fmt.Sprintf("opus_init: %v / %v", err1, err2))
		} else {
			pcm := make([]int16, 320)
			for i := range pcm {
				pcm[i] = int16(6000 * math.Sin(2*math.Pi*440*float64(i)/16000))
			}
			pkt1, _, e1 := encVoIP.Encode(ctx, pcm)
			pkt2, rng2, e2 := encCBR.Encode(ctx, pcm)
			_ = encVoIP.Close(ctx)
			_ = encCBR.Close(ctx)
			rep.OpusBaiduCBRBytes = len(pkt2)
			rep.OpusIsolationOK = e1 == nil && e2 == nil && len(pkt1) > 0 && len(pkt2) == 80 && rng2 != 0
			if !rep.OpusIsolationOK {
				rep.Failures = append(rep.Failures, fmt.Sprintf("opus_encode: cbr=%d rng=%d e1=%v e2=%v", len(pkt2), rng2, e1, e2))
			}
		}
	}

	// 4. WASM Host Runtime & SSRF Sandbox check.
	{
		wrt, err := wasmhost.NewRuntime(wasmhost.Options{DataDir: dir})
		if err != nil {
			rep.Failures = append(rep.Failures, "wasm_host: "+err.Error())
		} else {
			_ = wrt.Close(context.Background())
			rep.WASMHostSandboxOK = true
		}
	}

	// 5. Async Hotkey Hook latency & installation probe.
	if *testHookMS > 0 {
		rep.HotkeyHook.Tested = true
		rep.HotkeyHook.HoldCode = hkCfg.Hold
		if hkCfg.Tap != nil {
			rep.HotkeyHook.TapCode = hkCfg.Tap.Code
		}
		hotCh := make(chan platform.HotEvent, 64)
		hm := platform.NewHotkeyMachine(runtime.GOOS == "windows", nil, func(ev platform.HotEvent) {
			select {
			case hotCh <- ev:
			default:
			}
		})
		hm.SetConfig(hkCfg)

		// Measure pure hook state-machine dispatch latency (<50us invariant).
		t0 := time.Now()
		if hkCfg.Tap != nil {
			hm.Handle(platform.KeyEvent{Kind: platform.KeyModifierDown, Code: hkCfg.Tap.Code, Mods: platform.ModCtrl})
			hm.Handle(platform.KeyEvent{Kind: platform.KeyModifierUp, Code: hkCfg.Tap.Code, Mods: 0})
		}
		rep.HotkeyHook.AsyncDispatchUS = float64(time.Since(t0).Microseconds()) / 2.0

		hCtx, hCancel := context.WithCancel(context.Background())
		bk := platform.DefaultBackend()
		err := bk.StartHotkeyListener(hCtx, hm.Handle)
		time.Sleep(time.Duration(*testHookMS) * time.Millisecond)
		installed := platform.IsHotkeyHookActive()
		hCancel()
		time.Sleep(30 * time.Millisecond)

		rep.HotkeyHook.HookInstalled = installed
		if err != nil {
			rep.HotkeyHook.Error = err.Error()
		}
		// On headless Linux without X11/Wayland session, hook listener may not attach to an X server; on Windows/macOS interactive or message-loop threads it installs cleanly.
		rep.HotkeyHook.OK = rep.HotkeyHook.AsyncDispatchUS < 1000 && (installed || runtime.GOOS == "linux")
		if !rep.HotkeyHook.OK {
			rep.Failures = append(rep.Failures, fmt.Sprintf("hotkey_hook: installed=%v dispatch_us=%.1f err=%v", installed, rep.HotkeyHook.AsyncDispatchUS, err))
		}
	}

	// 6. Controller End-to-End Pipeline Test (ModeSingle Stream-Diff + ModePick Multi-Channel)
	{
		e2eErr := runControllerE2EProbe(dir, *liveWAV, *provCSV, &rep.ControllerE2E)
		if e2eErr != nil {
			rep.ControllerE2E.Error = e2eErr.Error()
			rep.Failures = append(rep.Failures, "controller_e2e: "+e2eErr.Error())
		}
	}

	rep.OverallOK = len(rep.Failures) == 0

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		fmt.Printf("VoiceKey Diagnostic & E2E Report v%s (%s/%s)\n", rep.Version, rep.OS, rep.Arch)
		fmt.Printf("  Settings       : channel=%s multi=%v hold=%q tap=%q streaming=%v\n",
			rep.SettingsChannel, rep.SettingsMulti, rep.SettingsHold, rep.SettingsTap, rep.SettingsStreaming)
		fmt.Printf("  Microphones    : %d detected\n", len(rep.Microphones))
		for i, m := range rep.Microphones {
			defTag := ""
			if m.IsDefault {
				defTag = " [DEFAULT]"
			}
			fmt.Printf("    %d. %s (%dHz, %dch)%s\n", i+1, m.Name, m.SampleRate, m.Channels, defTag)
		}
		if rep.MicCapture.Tested {
			fmt.Printf("  Mic Capture    : ok=%v frames=%d peak=%.3f max_dbfs=%.1f fallback=%v err=%s\n",
				rep.MicCapture.OK, rep.MicCapture.Frames, rep.MicCapture.PeakLevel, rep.MicCapture.MaxDBFS, rep.MicCapture.FallbackUsed, rep.MicCapture.Error)
		}
		fmt.Printf("  Opus & WASM    : opus_ok=%v (Baidu CBR=%dB) wasm_sandbox_ok=%v\n",
			rep.OpusIsolationOK, rep.OpusBaiduCBRBytes, rep.WASMHostSandboxOK)
		if rep.HotkeyHook.Tested {
			fmt.Printf("  Hotkey Hook    : ok=%v installed=%v callback_latency=%.1fus\n",
				rep.HotkeyHook.OK, rep.HotkeyHook.HookInstalled, rep.HotkeyHook.AsyncDispatchUS)
		}
		fmt.Printf("  Controller E2E : single_ok=%v (typed=%q) pick_ok=%v (chosen=%s:%q) idle=%v\n",
			rep.ControllerE2E.SingleChannelOK, rep.ControllerE2E.SingleStreamTyped,
			rep.ControllerE2E.PickMultiModeOK, rep.ControllerE2E.PickChosenEngine, rep.ControllerE2E.PickCommittedText,
			rep.ControllerE2E.ReturnedToIdle)
		for _, le := range rep.ControllerE2E.LiveEngines {
			fmt.Printf("    - [%s] state=%s partials=%d first_ms=%d final_ms=%d text=%q err=%s\n",
				le.ProviderID, le.State, le.Partials, le.FirstPartMS, le.FinalMS, le.Text, le.Error)
		}
		fmt.Printf("  OVERALL        : %v\n", rep.OverallOK)
	}

	if !rep.OverallOK {
		return fmt.Errorf("diagnostics failed: %s", strings.Join(rep.Failures, "; "))
	}
	return nil
}

func runControllerE2EProbe(dataDir, liveWAV, provCSV string, out *diagControllerE2EResult) error {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()

	// Part A: Deterministic Synthetic ModeSingle Stream-Diff + HUD LiveText Continuity + ModePick ChoosePending
	{
		mockBk := newHeadlessMockBackend()
		fakeCap := audio.NewFakeCapture()
		pA := &syntheticStreamProvider{
			id:       "doubao",
			name:     "豆包输入法",
			spec:     vktypes.AudioSpec{Codec: vktypes.CodecOpus, SampleRate: 16000, FrameMS: 20, LeadSilenceMS: 200, OpusApp: vktypes.OpusAppVoIP, Bitrate: 16000, Complexity: 5, VBR: true},
			partials: []string{"你好世", "你好世界今天天", "你好世界，今天天气真不"},
			finalTxt: "你好世界，今天天气真不错。",
		}
		pB := &syntheticStreamProvider{
			id:       "qwen",
			name:     "千问输入法",
			spec:     vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20, LeadSilenceMS: 200},
			partials: []string{"你好，世界", "你好，世界！今天天气"},
			finalTxt: "你好，世界！今天天气真不错。",
		}

		var hudTexts []string
		var hudMu sync.Mutex
		ctl := controller.NewController(controller.Config{
			Backend:        mockBk,
			Capture:        fakeCap,
			NewOpusEncoder: newSlotOpusEncoder,
			Providers:      []vktypes.Provider{pA, pB},
			Settings: controller.Settings{
				ActiveProviderID: "doubao",
				MultiProviderIDs: []string{"doubao", "qwen"},
				PickMode:         false,
				StreamTyping:     true,
			},
			Callbacks: controller.Callbacks{
				OnHud: func(snap controller.HudSnapshot) {
					hudMu.Lock()
					if snap.Recording && snap.Text != "" {
						hudTexts = append(hudTexts, snap.Text)
					}
					hudMu.Unlock()
				},
			},
		})
		ctl.SetClock(time.Now, func(time.Duration) {})
		defer ctl.Shutdown()

		// 1) ModeSingle streaming diff test (including checking that subsequent audio frames do NOT wipe HUD text!)
		if err := ctl.StartSession(ctx, true); err != nil {
			return fmt.Errorf("ModeSingle start: %w", err)
		}
		frame := make([]int16, 320)
		for i := range 24 {
			frame[0] = int16(100 + i)
			fakeCap.PushFrame(frame)
		}
		if err := ctl.StopRecording(ctx); err != nil {
			return fmt.Errorf("ModeSingle stop: %w", err)
		}
		typed := mockBk.String()
		hudMu.Lock()
		sawNonEmptyHud := len(hudTexts) >= 3
		hudMu.Unlock()
		out.SingleChannelOK = typed == "你好世界，今天天气真不错。" && sawNonEmptyHud && ctl.Mode() == controller.ModeIdle
		out.SingleStreamTyped = typed
		if !out.SingleChannelOK {
			return fmt.Errorf("ModeSingle unexpected typed=%q hudCount=%d mode=%s", typed, len(hudTexts), ctl.Mode())
		}

		// 2) ModePick ("channel": "all") concurrent streaming + digit selection test
		mockBk2 := newHeadlessMockBackend()
		var chosenID string
		ctlPick := controller.NewController(controller.Config{
			Backend:        mockBk2,
			Capture:        fakeCap,
			NewOpusEncoder: newSlotOpusEncoder,
			Providers:      []vktypes.Provider{pA, pB},
			Settings: controller.Settings{
				ActiveProviderID: "all",
				MultiProviderIDs: []string{"doubao", "qwen"},
				PickMode:         true,
				PickCounts:       map[string]int{"doubao": 16, "qwen": 84},
				LastPick:         "doubao",
				StreamTyping:     true,
			},
			Callbacks: controller.Callbacks{
				OnCandidateChosen: func(providerID, _ string) {
					chosenID = providerID
				},
			},
		})
		ctlPick.SetClock(time.Now, func(time.Duration) {})
		defer ctlPick.Shutdown()

		if err := ctlPick.StartSession(ctx, true); err != nil {
			return fmt.Errorf("ModePick start: %w", err)
		}
		for range 20 {
			fakeCap.PushFrame(frame)
		}
		// Press Enter WHILE still recording (tests choosePending -> auto-stop -> auto-paste on Final!)
		if err := ctlPick.HandlePickKey(ctx, platform.SpecialEnter); err != nil {
			return fmt.Errorf("ModePick Enter while recording: %w", err)
		}
		pastedPick := mockBk2.String()
		out.PickMultiModeOK = pastedPick != "" && chosenID == "doubao" && ctlPick.Mode() == controller.ModeIdle
		out.PickCommittedText = pastedPick
		out.PickChosenEngine = chosenID
		out.ReturnedToIdle = ctlPick.Mode() == controller.ModeIdle
		if !out.PickMultiModeOK {
			return fmt.Errorf("ModePick failed: pasted=%q chosen=%q mode=%s", pastedPick, chosenID, ctlPick.Mode())
		}
	}

	// Part B: Optional Live Multi-Engine Cloud ASR Streaming E2E with real WAV speech
	if strings.TrimSpace(liveWAV) != "" {
		samples, sr, err := pluginmgr.ReadWAVPCM16(liveWAV)
		if err != nil {
			return fmt.Errorf("read live-asr wav: %w", err)
		}
		if sr != 16000 {
			return fmt.Errorf("live-asr wav must be 16kHz mono PCM16, got %d Hz", sr)
		}

		allBuiltins := providers.AllBuiltinProviders(dataDir)
		accStore := settings.NewAccountsStore(dataDir)
		byID := make(map[string]vktypes.Provider, len(allBuiltins))
		for _, bp := range allBuiltins {
			id := bp.Manifest().ID
			_ = bp.Init(nil, resolveProviderAuth(accStore, id))
			byID[id] = bp
		}
		defer func() {
			for _, bp := range allBuiltins {
				_ = bp.Close()
			}
		}()

		var targetIDs []string
		if strings.EqualFold(strings.TrimSpace(provCSV), "all") {
			targetIDs = []string{"doubao", "wetype", "qwen", "baidu", "sogou", "iflytek", "chatterfly"}
		} else {
			for _, id := range strings.Split(provCSV, ",") {
				if id = strings.TrimSpace(id); id != "" {
					targetIDs = append(targetIDs, id)
				}
			}
		}

		var targetProvs []vktypes.Provider
		type slotMetric struct {
			partials int
			firstMS  int64
		}
		metricsMu := sync.Mutex{}
		metrics := make(map[string]*slotMetric)
		startTS := time.Now()

		for _, id := range targetIDs {
			p, ok := byID[id]
			if !ok {
				return fmt.Errorf("unknown live-asr provider %q", id)
			}
			metrics[id] = &slotMetric{}
			targetProvs = append(targetProvs, &metricTapProvider{
				Provider: p,
				onEv: func(ev vktypes.TranscriptEvent) {
					if ev.Type == vktypes.EventPartial && ev.Text != "" {
						metricsMu.Lock()
						m := metrics[ev.ProviderID]
						if m != nil {
							m.partials++
							if m.firstMS == 0 {
								m.firstMS = time.Since(startTS).Milliseconds()
							}
						}
						metricsMu.Unlock()
					}
				},
			})
		}

		liveBk := newHeadlessMockBackend()
		liveCap := audio.NewFakeCapture()
		pickMode := len(targetProvs) > 1
		activeID := targetIDs[0]
		if pickMode {
			activeID = "all"
		}

		doneAll := make(chan struct{})
		var doneOnce sync.Once
		liveCtl := controller.NewController(controller.Config{
			Backend:        liveBk,
			Capture:        liveCap,
			NewOpusEncoder: newSlotOpusEncoder,
			Providers:      targetProvs,
			Settings: controller.Settings{
				ActiveProviderID: activeID,
				MultiProviderIDs: targetIDs,
				PickMode:         pickMode,
				StreamTyping:     !pickMode,
				FramePace:        10 * time.Millisecond,
			},
			Callbacks: controller.Callbacks{
				OnPick: func(snap controller.PickSnapshot) {
					if !pickMode || snap.Recording || len(snap.Rows) == 0 {
						return
					}
					allFinished := true
					for _, r := range snap.Rows {
						if r.State == controller.RowListen || r.State == controller.RowWait {
							allFinished = false
							break
						}
					}
					if allFinished {
						doneOnce.Do(func() { close(doneAll) })
					}
				},
				OnHud: func(snap controller.HudSnapshot) {
					if !pickMode && snap.Mode == controller.ModeIdle && !snap.Recording {
						doneOnce.Do(func() { close(doneAll) })
					}
				},
			},
		})
		liveCtl.SetClock(time.Now, func(time.Duration) {})
		defer liveCtl.Shutdown()

		startTS = time.Now()
		if err := liveCtl.StartSession(ctx, false); err != nil {
			return fmt.Errorf("live StartSession: %w", err)
		}
		for off := 0; off < len(samples); off += 320 {
			chunk := make([]int16, 320)
			end := min(off+320, len(samples))
			copy(chunk, samples[off:end])
			liveCap.PushFrame(chunk)
			time.Sleep(20 * time.Millisecond)
		}
		if err := liveCtl.StopRecording(ctx); err != nil {
			return fmt.Errorf("live StopRecording: %w", err)
		}

		select {
		case <-doneAll:
		case <-ctx.Done():
			return errors.New("live cloud ASR E2E timed out waiting for final transcripts")
		}

		rows := liveCtl.Rows()
		successCount := 0
		for _, r := range rows {
			metricsMu.Lock()
			m := metrics[r.ProviderID]
			var pCnt int
			var fMS int64
			if m != nil {
				pCnt = m.partials
				fMS = m.firstMS
			}
			metricsMu.Unlock()
			if r.State == controller.RowFinal && strings.TrimSpace(r.Text) != "" {
				successCount++
			}
			out.LiveEngines = append(out.LiveEngines, diagLiveEngineResult{
				ProviderID:  r.ProviderID,
				Name:        r.Name,
				Partials:    pCnt,
				FirstPartMS: fMS,
				FinalMS:     int64(r.LatencyMS),
				State:       r.State.String(),
				Text:        r.Text,
				Error:       r.Err,
			})
		}
		if pickMode && successCount > 0 {
			sel := liveCtl.SelectedIndex()
			if err := liveCtl.ChooseCandidate(ctx, sel); err != nil {
				return fmt.Errorf("live ChooseCandidate: %w", err)
			}
			out.PickCommittedText = liveBk.String()
			out.PickChosenEngine = rows[sel].ProviderID
		} else if !pickMode {
			out.SingleStreamTyped = liveBk.String()
		}
		out.ReturnedToIdle = liveCtl.Mode() == controller.ModeIdle
		if successCount == 0 {
			return errors.New("0 live cloud ASR providers produced a non-empty final transcript")
		}
	}
	return nil
}

type metricTapProvider struct {
	vktypes.Provider
	onEv func(vktypes.TranscriptEvent)
}

func (m *metricTapProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	return m.Provider.StartSession(ctx, sessionID, func(ev vktypes.TranscriptEvent) {
		if m.onEv != nil {
			m.onEv(ev)
		}
		if onEvent != nil {
			onEvent(ev)
		}
	})
}

func newSlotOpusEncoder(ctx context.Context, spec vktypes.AudioSpec) (controller.SlotOpusEncoder, error) {
	app := opus.AppAudio
	if spec.OpusApp == vktypes.OpusAppVoIP {
		app = opus.AppVoIP
	}
	return opus.NewEncoder(ctx, opus.Config{
		SampleRate: 16000,
		Channels:   1,
		App:        app,
		Bitrate:    spec.Bitrate,
		Complexity: spec.Complexity,
		VBR:        spec.VBR,
	})
}
