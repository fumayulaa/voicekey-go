package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/assets"
	"github.com/fumayulaa/voicekey-go/internal/applog"
	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/ipc"
	"github.com/fumayulaa/voicekey-go/internal/jev"
	"github.com/fumayulaa/voicekey-go/internal/offline"
	"github.com/fumayulaa/voicekey-go/internal/opus"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/pluginmgr"
	"github.com/fumayulaa/voicekey-go/internal/pluginrt"
	"github.com/fumayulaa/voicekey-go/internal/providers"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/stats"
	vkui "github.com/fumayulaa/voicekey-go/internal/ui"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
	"github.com/fumayulaa/voicekey-go/internal/wasmhost"
)

const AppVersion = "1.0.7"

// AppCommit may be injected via -ldflags "-X main.AppCommit=<sha>".
var AppCommit = ""

func resolvedAppCommit() string {
	if s := strings.TrimSpace(AppCommit); s != "" {
		return s
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) > 0 {
				if len(s.Value) > 12 {
					return s.Value[:12]
				}
				return s.Value
			}
		}
	}
	return "dev"
}

func shouldHideWindowOnClose(evQuitting, appQuitting bool) bool {
	return !evQuitting && !appQuitting
}

func startReplacementProcess(exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	return cmd.Start()
}

func logUtteranceOutcome(appLog *applog.Logger, out controller.UtteranceOutcome) {
	if appLog == nil {
		return
	}
	appLog.Info("utterance_done",
		slog.String("mode", out.Mode.String()),
		slog.String("outcome", out.Status),
		slog.String("provider", out.ProviderID),
		slog.String("app_name", out.TargetApp),
		slog.Int64("duration_ms", out.DurationMS),
		slog.Int64("latency_ms", out.LatencyMS),
		slog.Int("char_count", len([]rune(out.Text))),
		slog.String("error_code", applog.NormalizeErrorCode(out.ErrorCode)),
	)
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Printf("voicekey-go v%s (%s/%s, %s, CGO_ENABLED=0)\n", AppVersion, runtime.GOOS, runtime.GOARCH, runtime.Version())
			return
		case "doctor":
			if err := runDoctor(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "doctor failed: %v\n", err)
				os.Exit(1)
			}
			return
		case "diag", "e2e":
			if err := runDiag(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "diag failed: %v\n", err)
				os.Exit(1)
			}
			return
		case "plugin":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err := pluginmgr.RunPluginCLI(ctx, os.Args[2:], pluginmgr.CLIOptions{
				DataDir: settings.DataDir(),
				Stdout:  os.Stdout,
				Stderr:  os.Stderr,
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "voicekey plugin error: %v\n", err)
				os.Exit(1)
			}
			return
		case "test-builtin":
			if err := runTestBuiltin(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "test-builtin error: %v\n", err)
				os.Exit(1)
			}
			return
		case "profile":
			if err := runProfileCLI(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "voicekey profile error: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	if err := runDesktopApp(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "voicekey fatal: %v\n", err)
		os.Exit(1)
	}
}

type doctorReport struct {
	Version               string   `json:"version"`
	GoVersion             string   `json:"go_version"`
	OS                    string   `json:"os"`
	Arch                  string   `json:"arch"`
	DataDir               string   `json:"data_dir"`
	BuiltinProviders      []string `json:"builtin_providers"`
	InstalledWASMPlugins  []string `json:"installed_wasm_plugins"`
	MicrophoneCount       int      `json:"microphone_count"`
	OpusSelfTest          string   `json:"opus_self_test"`
	OpusBaiduCBRBytes     int      `json:"opus_baidu_cbr_bytes"`
	OpusFinalRangeNonZero bool     `json:"opus_final_range_nonzero"`
	AccessibilityGranted  bool     `json:"accessibility_granted"`
}

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON report")
	dataDir := fs.String("data-dir", "", "Override VoiceKey data directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dataDir != "" {
		settings.SetDataDir(*dataDir)
	}
	dir := settings.DataDir()

	builtins := providers.AllBuiltinProviders(dir)
	builtinIDs := make([]string, 0, len(builtins))
	for _, p := range builtins {
		builtinIDs = append(builtinIDs, p.Manifest().ID)
	}

	store := pluginmgr.NewStore(dir)
	regFile, _ := store.Load()
	wasmIDs := make([]string, 0, len(regFile.Plugins))
	for _, rec := range regFile.Plugins {
		wasmIDs = append(wasmIDs, fmt.Sprintf("%s@%s(enabled=%v)", rec.Manifest.ID, rec.Manifest.Version, rec.Enabled))
	}

	mics, _ := audio.ListMicrophones()

	ctx := context.Background()
	enc, err := opus.NewEncoder(ctx, opus.Config{
		SampleRate: 16000,
		Channels:   1,
		App:        opus.AppAudio,
		Bitrate:    32000,
		Complexity: 10,
		VBR:        false,
	})
	if err != nil {
		return fmt.Errorf("opus self-test init: %w", err)
	}
	defer enc.Close(ctx)
	pcm := make([]int16, 320)
	for i := range pcm {
		pcm[i] = int16((i % 32) * 400)
	}
	pkt, rng, err := enc.Encode(ctx, pcm)
	if err != nil {
		return fmt.Errorf("opus self-test encode: %w", err)
	}
	if len(pkt) != 80 {
		return fmt.Errorf("opus CBR invariant failed: got %d bytes, want 80", len(pkt))
	}

	bk := platform.DefaultBackend()
	rep := doctorReport{
		Version:               AppVersion,
		GoVersion:             runtime.Version(),
		OS:                    runtime.GOOS,
		Arch:                  runtime.GOARCH,
		DataDir:               dir,
		BuiltinProviders:      builtinIDs,
		InstalledWASMPlugins:  wasmIDs,
		MicrophoneCount:       len(mics),
		OpusSelfTest:          "ok",
		OpusBaiduCBRBytes:     len(pkt),
		OpusFinalRangeNonZero: rng != 0,
		AccessibilityGranted:  bk.IsAccessibilityGranted(),
	}

	if *asJSON {
		out := json.NewEncoder(os.Stdout)
		out.SetIndent("", "  ")
		return out.Encode(rep)
	}
	fmt.Printf("VoiceKey v%s (%s/%s, %s)\n", rep.Version, rep.OS, rep.Arch, rep.GoVersion)
	fmt.Printf("  DataDir          : %s\n", rep.DataDir)
	fmt.Printf("  Built-in Engines : %d (%s)\n", len(rep.BuiltinProviders), strings.Join(rep.BuiltinProviders, ", "))
	fmt.Printf("  WASM Plugins     : %d\n", len(rep.InstalledWASMPlugins))
	fmt.Printf("  Microphones      : %d\n", rep.MicrophoneCount)
	fmt.Printf("  Opus Self-Test   : %s (Baidu 32kbps CBR = %dB, final_range_ok=%v)\n", rep.OpusSelfTest, rep.OpusBaiduCBRBytes, rep.OpusFinalRangeNonZero)
	fmt.Printf("  Accessibility    : %v\n", rep.AccessibilityGranted)
	return nil
}

func runTestBuiltin(args []string) error {
	fs := flag.NewFlagSet("test-builtin", flag.ContinueOnError)
	fast := fs.Bool("fast", false, "Stream frames without 20ms real-time sleep")
	asJSON := fs.Bool("json", false, "Emit JSON result")
	dataDir := fs.String("data-dir", "", "Override VoiceKey data directory")
	anonymize := fs.String("anonymize", "off", "Cloud voiceprint anonymization mode: off | standard | strong")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dataDir != "" {
		settings.SetDataDir(*dataDir)
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return errors.New("usage: voicekey test-builtin [--fast] [--json] [--anonymize off|standard|strong] [--data-dir DIR] <provider-id> <sample.wav>")
	}
	providerID, wavPath := rest[0], rest[1]
	dir := settings.DataDir()

	var target vktypes.Provider
	for _, p := range providers.AllBuiltinProviders(dir) {
		if p.Manifest().ID == providerID {
			target = p
			break
		}
	}
	if target == nil {
		return fmt.Errorf("unknown built-in provider %q", providerID)
	}

	accStore := settings.NewAccountsStore(dir)
	auth := resolveProviderAuth(accStore, providerID)
	if err := target.Init(nil, auth); err != nil {
		return err
	}
	defer target.Close()

	samples, sr, err := pluginmgr.ReadWAVPCM16(wavPath)
	if err != nil {
		return err
	}
	if sr != 16000 {
		return fmt.Errorf("sample.wav must be 16kHz mono PCM16, got %d Hz", sr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	spec := target.Manifest().Audio
	var opusEnc controller.SlotOpusEncoder
	if spec.Codec == vktypes.CodecOpus {
		opusEnc, err = newSlotOpusEncoder(ctx, spec)
		if err != nil {
			return err
		}
		defer opusEnc.Close(ctx)
	}

	start := time.Now()
	doneCh := make(chan vktypes.TranscriptEvent, 1)
	var finalOnce sync.Once
	var partialCount int
	var firstPartialMS int64
	sess, err := target.StartSession(ctx, "cli-test", func(ev vktypes.TranscriptEvent) {
		switch ev.Type {
		case vktypes.EventPartial:
			partialCount++
			if firstPartialMS == 0 {
				firstPartialMS = time.Since(start).Milliseconds()
			}
			if !*asJSON {
				fmt.Printf("… %s\n", ev.Text)
			}
		case vktypes.EventFinal, vktypes.EventError, vktypes.EventAuthExpired:
			finalOnce.Do(func() { doneCh <- ev })
		}
	})
	if err != nil {
		return err
	}

	var anon *audio.VoiceAnonymizer
	if target.Manifest().Kind != "offline" && audio.NormalizeVoicePrivacyMode(*anonymize) != audio.VoicePrivacyOff {
		anon = audio.NewVoiceAnonymizer(*anonymize)
	}
	leadFrames := spec.LeadSilenceMS / 20
	var seq uint32
	zeroPCM := make([]int16, 320)
	pushPCM := func(pcm []int16, isLast bool) error {
		seq++
		fr := vktypes.EncodedFrame{Seq: seq, PCM16: pcm, IsLast: isLast}
		if opusEnc != nil {
			pkt, rng, err := opusEnc.Encode(ctx, pcm)
			if err != nil {
				return err
			}
			fr.RawBytes = pkt
			fr.FinalRange = rng
		} else {
			raw := make([]byte, len(pcm)*2)
			for i, s := range pcm {
				binary.LittleEndian.PutUint16(raw[i*2:], uint16(s))
			}
			fr.RawBytes = raw
		}
		return sess.PushFrame(ctx, fr)
	}

	for i := 0; i < leadFrames; i++ {
		if err := pushPCM(zeroPCM, false); err != nil {
			return err
		}
		if !*fast {
			time.Sleep(20 * time.Millisecond)
		}
	}
	for off := 0; off < len(samples); off += 320 {
		end := off + 320
		var chunk []int16
		if end <= len(samples) {
			chunk = samples[off:end]
		} else {
			chunk = make([]int16, 320)
			copy(chunk, samples[off:])
		}
		if anon != nil {
			chunk = anon.ProcessFrame(chunk)
		}
		if err := pushPCM(chunk, end >= len(samples)); err != nil {
			return err
		}
		if !*fast {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if err := sess.Finish(ctx); err != nil {
		return err
	}

	select {
	case ev := <-doneCh:
		elapsedMS := time.Since(start).Milliseconds()
		anonMode := audio.VoicePrivacyOff
		var anonSemi, anonAlpha float64
		if anon != nil {
			anonMode = anon.Mode()
			anonSemi, anonAlpha = anon.Params()
		}
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"provider_id":         providerID,
				"type":                ev.Type,
				"text":                ev.Text,
				"partials":            partialCount,
				"first_partial_ms":    firstPartialMS,
				"error":               ev.Message,
				"elapsed_ms":          elapsedMS,
				"anonymize_mode":      anonMode,
				"anonymize_semitones": anonSemi,
				"anonymize_alpha":     anonAlpha,
			})
		}
		if ev.Type == vktypes.EventFinal {
			fmt.Printf("FINAL: %s (%.2fs, partials=%d)\n", ev.Text, float64(elapsedMS)/1000.0, partialCount)
			return nil
		}
		return fmt.Errorf("%s: %s", ev.Type, ev.Message)
	case <-ctx.Done():
		_ = sess.Cancel()
		return ctx.Err()
	}
}

func extractDeepLinkArg(args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "voicekey://") {
			return a
		}
	}
	return ""
}

func parseDesktopFlags(args []string) (headlessNoShow bool, replace bool, debugLog bool) {
	if os.Getenv("VOICEKEY_DEBUG") == "1" {
		debugLog = true
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--data-dir":
			if i+1 < len(args) {
				settings.SetDataDir(args[i+1])
				i++
			}
		case "--minimized", "--tray-only", "--hidden":
			headlessNoShow = true
		case "--replace", "--restart":
			replace = true
		case "--debug":
			debugLog = true
		}
	}
	return headlessNoShow, replace, debugLog
}

func probeRunningDaemonVersion(dataDir string) (version string, running bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	var status struct {
		Version string `json:"version"`
	}
	if err := ipc.NewClient(dataDir).Call(ctx, ipc.MethodSessionStatus, nil, &status); err != nil {
		return "", false
	}
	return strings.TrimSpace(status.Version), true
}

func quitRunningDaemonAndAcquireLock(dataDir string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	_ = ipc.NewClient(dataDir).Call(ctx, ipc.MethodDaemonQuit, nil, nil)
	cancel()

	deadline := time.Now().Add(timeout)
	for {
		if mygo.App.RequestSingleInstanceLock() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func buildHotkeyConfigFromSettings(cfg settings.Settings) platform.HotkeyConfig {
	var combo *platform.Combo
	if cfg.HoldCombo != nil {
		combo = &platform.Combo{
			Codes: append([]uint32(nil), cfg.HoldCombo.Codes...),
			Name:  cfg.HoldCombo.Name,
		}
	}
	var tap *platform.Shortcut
	if cfg.TapShortcut != nil {
		tap = &platform.Shortcut{
			Code: cfg.TapShortcut.Code,
			Mods: cfg.TapShortcut.Mods,
			Name: cfg.TapShortcut.Name,
		}
	}
	return platform.ResolveHotkeyConfig(cfg.HoldKey, combo, tap)
}

func buildControllerSettings(cfg settings.Settings) controller.Settings {
	lastPick := ""
	if cfg.LastPick != nil {
		lastPick = *cfg.LastPick
	}
	pickCounts := make(map[string]int, len(cfg.PickCounts))
	for k, v := range cfg.PickCounts {
		pickCounts[k] = v
	}
	return controller.Settings{
		ActiveProviderID:    cfg.Channel,
		MultiProviderIDs:    append([]string(nil), cfg.Multi...),
		PickMode:            cfg.Channel == "all",
		PickCounts:          pickCounts,
		LastPick:            lastPick,
		HoldKeyLabel:        cfg.HoldDisplayName(),
		TapKeyLabel:         cfg.TapDisplayName(),
		StreamTyping:        cfg.Streaming,
		LiveTextDisabled:    !cfg.LiveText,
		SilenceStopDisabled: !cfg.SilenceStop,
		StripPunctuation:        cfg.StripPunctuation,
		AddTrailingSpace:        cfg.AddTrailingSpace,
		FocusChangeAction:       cfg.FocusChangeAction,
		VoicePrivacyMode:        cfg.VoicePrivacyMode,
		ForcePasteWithoutTarget: cfg.ForcePasteWithoutTarget,
		PostSpeechSilence:       time.Duration(cfg.Silence * float64(time.Second)),
		FramePace:           0,
		ToastDuration:       2200 * time.Millisecond,
		VolumeDuckEnabled:   cfg.LowerSystemVolume,
		VolumeFraction:      cfg.RetainedSystemVolumeFraction(),
		JevEnabled:          cfg.Jev.Mode != jev.ModeOff,
		PickGrace:           time.Duration(cfg.Jev.SelectionWaitMS) * time.Millisecond,
	}
}

func trayStatusHeading(cfg settings.Settings, paused, hookActive bool) string {
	if !hookActive {
		return "⚠ 辅助功能未授权 · 点击前往设置"
	}
	if paused {
		return "已暂停监听"
	}
	return fmt.Sprintf("长按 %s 或点按 %s 说话", cfg.HoldDisplayName(), cfg.TapDisplayName())
}

func copyTextToClipboard(text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("pbcopy")
	case "windows":
		cmd = exec.Command("clip")
	default:
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			if _, err := exec.LookPath("wl-copy"); err == nil {
				cmd = exec.Command("wl-copy")
			}
		}
		if cmd == nil {
			if _, err := exec.LookPath("xclip"); err == nil {
				cmd = exec.Command("xclip", "-selection", "clipboard")
			} else {
				cmd = exec.Command("xsel", "--clipboard", "--input")
			}
		}
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func openFileInEditor(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", path).Start()
	case "windows":
		return exec.Command("notepad", path).Start()
	default:
		return exec.Command("xdg-open", path).Start()
	}
}

func formatTrayTranscriptLabel(idx int, e stats.RecentPlainEntry) string {
	singleLine := strings.Join(strings.Fields(e.Text), " ")
	runes := []rune(singleLine)
	if len(runes) > 26 {
		singleLine = string(runes[:26]) + "…"
	}
	shortTS := ""
	if len(e.Timestamp) >= 16 {
		shortTS = e.Timestamp[11:16] + " "
	}
	return fmt.Sprintf("%d. %s%s", idx+1, shortTS, singleLine)
}

func openDirInExplorer(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", path).Start()
	case "windows":
		return exec.Command("explorer.exe", path).Start()
	default:
		return exec.Command("xdg-open", path).Start()
	}
}

func runDesktopApp(args []string) error {
	trayOnlyFlag, replaceFlag, debugLogFlag := parseDesktopFlags(args)
	dataDir := settings.DataDir()
	bootTime := time.Now()
	appCommit := resolvedAppCommit()

	mygo.App.SetName("VoiceKey")
	mygo.App.SetVersion(AppVersion)

	shouldReplace := replaceFlag
	if !shouldReplace {
		if runningVer, ok := probeRunningDaemonVersion(dataDir); ok && runningVer != AppVersion {
			shouldReplace = true
		}
	}
	if shouldReplace {
		if !quitRunningDaemonAndAcquireLock(dataDir, 8*time.Second) {
			return nil
		}
	} else if !mygo.App.RequestSingleInstanceLock() {
		if dl := extractDeepLinkArg(args); dl != "" {
			if spec, err := ipc.ParseDeepLink(dl); err == nil {
				_ = ipc.NewClient(dataDir).Call(context.Background(), ipc.MethodPluginInstallDeeplink, spec, nil)
			}
		}
		return nil
	}

	// Initialize structured rotating logger AFTER acquiring the single-instance
	// lock and BEFORE mygo.App.Run() so crash.log deltas are inspected before
	// mygo's >1 MiB startup truncation.
	logDir, pathErr := mygo.App.Path(mygo.PathLogs)
	if pathErr != nil || strings.TrimSpace(logDir) == "" {
		logDir = applog.DefaultLogDir("VoiceKey")
	}
	appLog := applog.Open(applog.Options{
		Dir:          logDir,
		MaxFileBytes: applog.DefaultMaxFileBytes,
		MaxFiles:     applog.DefaultMaxFiles,
		QueueSize:    applog.DefaultQueueSize,
		Debug:        debugLogFlag,
		Build: applog.BuildInfo{
			Version: AppVersion,
			Commit:  appCommit,
			BootID:  applog.NewBootID(),
			PID:     os.Getpid(),
			OS:      runtime.GOOS,
			Arch:    runtime.GOARCH,
		},
	})
	defer appLog.Close(1500 * time.Millisecond)

	startupAnomaly := appLog.InspectStartupCrash()
	appLog.Info("app_start",
		slog.String("version", AppVersion),
		slog.String("commit", appCommit),
		slog.String("os", runtime.GOOS),
		slog.String("arch", runtime.GOARCH),
		slog.Bool("elevated", platform.IsProcessElevated()),
		slog.Bool("debug", debugLogFlag),
		slog.Bool("baseline_init", startupAnomaly.BaselineInit),
	)
	switch startupAnomaly.Kind {
	case "previous_crash_detected":
		appLog.Error("previous_crash_detected",
			slog.String("prev_boot_id", startupAnomaly.PrevBootID),
			slog.Int("prev_pid", startupAnomaly.PrevPID),
			slog.Int64("crash_bytes_delta", startupAnomaly.CrashBytes),
			slog.String("crash_signal", startupAnomaly.CrashSignal),
			slog.String("crash_frame", startupAnomaly.CrashFrame),
		)
	case "unclean_exit":
		appLog.Warn("unclean_exit",
			slog.String("prev_boot_id", startupAnomaly.PrevBootID),
			slog.Int("prev_pid", startupAnomaly.PrevPID),
			slog.String("source", startupAnomaly.PrevQuitSource),
		)
	}

	var (
		hotEventDropped atomic.Uint64
		replayDropped   atomic.Uint64
	)

	// Keep the tray daemon alive when all windows are hidden/closed, and track explicit Quit
	// so window OnClose hides instead of destroying/blocking mygo.App.Quit().
	var appQuitting atomic.Bool
	mygo.App.OnWindowAllClosed(func() {})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		appQuitting.Store(true)
		src := "before_quit"
		if e != nil && e.SessionEnding {
			src = "session_ending"
		}
		appLog.RecordQuitIntent(src)
	})
	mygo.App.OnQuitCanceled(func() {
		appQuitting.Store(false)
		appLog.ClearQuitIntent()
	})
	if runtime.GOOS == "darwin" {
		mygo.App.SetActivationPolicy("accessory")
	}

	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	var cfgMu sync.Mutex
	cfg, _ := settings.LoadSettings(dataDir)
	accStore := settings.NewAccountsStore(dataDir)
	pluginStore := pluginmgr.NewStore(dataDir)

	wasmRT, err := wasmhost.NewRuntime(wasmhost.Options{DataDir: dataDir})
	if err != nil {
		return fmt.Errorf("init wasm runtime: %w", err)
	}
	defer wasmRT.Close(context.Background())

	registry := pluginrt.NewRegistry()
	defer registry.Close()

	loadAllProviders := func(curCfg settings.Settings) ([]vktypes.Provider, []vktypes.ChannelInfo, []vktypes.PluginManifest) {
		for _, id := range registry.List() {
			_ = registry.Unregister(id)
		}
		var allProvs []vktypes.Provider
		var chanInfos []vktypes.ChannelInfo
		var wasmManifests []vktypes.PluginManifest

		for _, bp := range providers.AllBuiltinProviders(dataDir) {
			m := bp.Manifest()
			auth := resolveProviderAuth(accStore, m.ID)
			_ = bp.Init(nil, auth)
			_ = registry.Register(bp)
			allProvs = append(allProvs, bp)
			chanInfos = append(chanInfos, vktypes.ChannelInfo{
				ID:          m.ID,
				Name:        m.Name,
				Kind:        "builtin",
				Description: m.Description,
				Enabled:     true,
				LoggedIn:    auth != "" || m.Auth.Type == "none",
			})
		}

		flutePath := filepath.Join(dataDir, "offline", "model.flute")
		if offline.Supported() {
			if _, err := os.Stat(flutePath); err == nil {
				exe, _ := os.Executable()
				wp := offline.NewWorkerProvider("offline", "离线引擎 (Flute)", exe, flutePath)
				_ = registry.Register(wp)
				allProvs = append(allProvs, wp)
				chanInfos = append(chanInfos, vktypes.ChannelInfo{
					ID:      "offline",
					Name:    "离线引擎 (Flute)",
					Kind:    "builtin",
					Enabled: true,
				})
			}
		}

		if rf, err := pluginStore.Load(); err == nil {
			for _, rec := range rf.Plugins {
				m := rec.Manifest
				m.Enabled = rec.Enabled
				wasmManifests = append(wasmManifests, m)
				if !rec.Enabled {
					continue
				}
				wasmBytes, verifiedM, err := pluginStore.ReadVerifiedWASM(rec.Manifest.ID)
				if err != nil {
					continue
				}
				loadCtx, loadCancel := context.WithTimeout(appCtx, 5*time.Second)
				pp, err := wasmRT.LoadPlugin(loadCtx, wasmBytes, verifiedM)
				loadCancel()
				if err != nil {
					continue
				}
				_ = pp.Init(rec.Config, rec.Auth)
				_ = registry.Register(pp)
				allProvs = append(allProvs, pp)
				chanInfos = append(chanInfos, vktypes.ChannelInfo{
					ID:          verifiedM.ID,
					Name:        verifiedM.Name,
					Kind:        "plugin",
					Description: verifiedM.Description,
					Enabled:     true,
				})
			}
		}

		// Always include "all" ("多渠道（说完挑选）") in tray selector matching original VoiceKey!
		chanInfos = append(chanInfos, vktypes.ChannelInfo{
			ID:      "all",
			Name:    "多渠道（说完挑选）",
			Kind:    "multi",
			Enabled: true,
		})

		members := make([]pluginrt.GroupMember, 0, len(curCfg.Multi))
		for _, mid := range curCfg.Multi {
			members = append(members, pluginrt.GroupMember{ProviderID: mid, Weight: 1})
		}
		if len(members) >= 2 {
			_ = registry.DefineGroup(pluginrt.GroupSpec{
				ID:       "default",
				Name:     "智能容灾路由组 (默认)",
				Strategy: pluginrt.StrategySmart,
				Members:  members,
			})
			if gp, ok := registry.Get("group/default"); ok {
				allProvs = append(allProvs, gp)
				chanInfos = append(chanInfos, vktypes.ChannelInfo{
					ID:      "group/default",
					Name:    "智能容灾路由组 (group/default)",
					Kind:    "group",
					Enabled: true,
				})
			}
		}
		for _, rg := range curCfg.RoutingGroups {
			var gm []pluginrt.GroupMember
			for _, ch := range rg.Channels {
				gm = append(gm, pluginrt.GroupMember{ProviderID: ch, Weight: 1})
			}
			if len(gm) > 0 {
				_ = registry.DefineGroup(pluginrt.GroupSpec{
					ID:       rg.ID,
					Name:     rg.Name,
					Strategy: pluginrt.StrategySmart,
					Members:  gm,
				})
				if gp, ok := registry.Get("group/" + rg.ID); ok {
					allProvs = append(allProvs, gp)
					chanInfos = append(chanInfos, vktypes.ChannelInfo{
						ID:      "group/" + rg.ID,
						Name:    rg.Name,
						Kind:    "group",
						Enabled: true,
					})
				}
			}
		}
		return allProvs, chanInfos, wasmManifests
	}

	provs, chanInfos, wasmManifests := loadAllProviders(cfg)

	backend := platform.DefaultBackend()
	capture := audio.NewMyGoCapture(cfg.Mic)
	var soundPlayer *audio.SoundCuePlayer
	var soundMu sync.Mutex

	hudState := vkui.NewHudState()
	hudState.Theme.Set(cfg.Theme)
	pickState := vkui.NewPickState()
	settingsState := vkui.NewSettingsState()
	settingsState.PermGranted.Set(backend.IsAccessibilityGranted())
	settingsState.Plugins.Set(wasmManifests)
	settingsState.ActiveEngine.Set(cfg.Channel)
	settingsState.MultiChannels.Set(append([]string(nil), cfg.Multi...))
	settingsState.StreamTyping.Set(cfg.Streaming)
	settingsState.LiveText.Set(cfg.LiveText)
	settingsState.SilenceStop.Set(cfg.SilenceStop)
	settingsState.PostSpeechSeconds.Set(cfg.Silence)
	settingsState.SoundEnabled.Set(cfg.SoundEnabled)
	settingsState.VolumeDucking.Set(cfg.LowerSystemVolume)
	settingsState.VolumeReduction.Set(float64(cfg.LowerSystemVolumePercent))
	settingsState.VoicePrivacyMode.Set(cfg.VoicePrivacyMode)
	settingsState.PasteFallback.Set(cfg.ForcePasteWithoutTarget)
	settingsState.StripPunctuation.Set(cfg.StripPunctuation)
	settingsState.AddTrailing.Set(cfg.AddTrailingSpace)
	settingsState.FocusChangeAction.Set(cfg.FocusChangeAction)
	settingsState.HistoryEnabled.Set(cfg.HistoryEnabled)
	settingsState.OpenAtLogin.Set(cfg.Autostart)
	settingsState.AlwaysShowFloat.Set(cfg.AlwaysShowFloat)
	settingsState.Theme.Set(cfg.Theme)
	settingsState.JevEnabled.Set(cfg.Jev.Mode != jev.ModeOff)
	settingsState.JevWaitMS.Set(float64(cfg.Jev.SelectionWaitMS))
	settingsState.JevThreshold.Set(string(cfg.Jev.SelectionThreshold))
	settingsState.HoldKeyID.Set(cfg.HoldKey)
	settingsState.HoldKeyName.Set(cfg.HoldDisplayName())
	settingsState.TapKeyName.Set(cfg.TapDisplayName())
	settingsState.SelectedMicID.Set(cfg.Mic)
	var trayMics []audio.DeviceInfo
	if mics, merr := audio.ListMicrophones(); merr == nil {
		trayMics = mics
		settingsState.AvailableMics.Set(mics)
		for _, m := range mics {
			if cfg.Mic != "" && m.ID == cfg.Mic {
				settingsState.SelectedMic.Set(m.Name)
			}
		}
	}
	// Background connection/TLS Prewarm for active & multi-channel ASR providers
	go func(initProvs []vktypes.Provider, initCfg settings.Settings) {
		pwCtx, pwCancel := context.WithTimeout(appCtx, 6*time.Second)
		defer pwCancel()
		want := map[string]bool{initCfg.Channel: true}
		if initCfg.Channel == "all" || strings.HasPrefix(initCfg.Channel, "group/") {
			for _, m := range initCfg.Multi {
				want[m] = true
			}
		}
		for _, p := range initProvs {
			if want[p.Manifest().ID] {
				_ = p.Prewarm(pwCtx)
			}
		}
	}(provs, cfg)
	settingsState.QwenApp.LoggedIn.Set(accStore.Has(settings.QwenAppLogin))
	if settingsState.QwenApp.LoggedIn.Peek() {
		settingsState.QwenApp.Status.Set("已登录")
	}
	settingsState.Bageshuo.LoggedIn.Set(accStore.Has(settings.BageshuoLogin))
	if settingsState.Bageshuo.LoggedIn.Peek() {
		settingsState.Bageshuo.Status.Set("已登录")
	}
	if cfg.Onboarded {
		settingsState.ActivePage.Set(vkui.PageRecognize)
	} else {
		settingsState.ActivePage.Set(vkui.PageOnboarding)
	}

	var hudWin, pickWin, floatWin, settingsWin *mygo.Window
	floatState := vkui.NewFloatPillState()
	statsStore, _ := stats.Open(dataDir, cfg.HistoryEnabled, cfg.HistoryLimit)
	if statsStore != nil {
		defer statsStore.Close()
	}
	recentPlain := stats.OpenRecentPlain(dataDir, stats.DefaultRecentPlainLimit)
	var hm *platform.HotkeyMachine
	overlayCoord := vkui.NewOverlayCoordinator(cfg.AlwaysShowFloat)
	var floatShownOnce atomic.Bool
	syncHotkeyPicking := func() {
		picking, sessionActive := overlayCoord.HotkeyState()
		if hm != nil {
			hm.SetPicking(picking)
			hm.SetSessionActive(sessionActive)
		}
	}
	refreshStatsUI := func(period string) {
		if statsStore == nil || settingsWin == nil {
			return
		}
		if period == "" {
			period = settingsState.StatsPeriod.Peek()
		}
		sum := statsStore.Summary(period)
		recs := statsStore.Recent(30)
		settingsWin.Update(func() {
			settingsState.StatsSummary.Set(sum)
			settingsState.HistoryRecords.Set(recs)
		})
	}

	var rebuildTrayFn func()
	var syncMeterPreviewFn func()
	var syncFloatPillFn func()

	ctl := controller.NewController(controller.Config{
		Backend:         backend,
		Capture:         capture,
		NewOpusEncoder:  newSlotOpusEncoder,
		Providers:       provs,
		AsyncProviderIO: true,
		JevPick: func(ctx context.Context, rows []controller.CandidateRow) (int, error) {
			cfgMu.Lock()
			jcfg := cfg.Jev
			cfgMu.Unlock()
			if jcfg.Mode == jev.ModeOff {
				return 0, errors.New("jev disabled")
			}
			texts := make([]string, len(rows))
			for i, r := range rows {
				texts[i] = r.Text
			}
			picked, err := jev.Pick(ctx, jcfg, texts)
			if err != nil {
				return 0, err
			}
			return picked.Index, nil
		},
		Settings: buildControllerSettings(cfg),
		Callbacks: controller.Callbacks{
			OnHud: func(snap controller.HudSnapshot) {
				plan := overlayCoord.OnHud(snap)
				if !plan.Accepted {
					return
				}
				if plan.VisChanged || plan.PendingChanged {
					stage := "idle"
					switch {
					case snap.PendingConfirm:
						stage = "pending_confirm"
					case snap.Recording:
						stage = "recording"
					case snap.Processing:
						stage = "stopping"
					case snap.Err != "":
						stage = "error_toast"
					}
					errCode := applog.NormalizeErrorCode(snap.Err)
					if snap.PendingConfirm && (errCode == "" || errCode == "provider_error") {
						errCode = "focus_changed"
					}
					appLog.Info("hud_transition",
						slog.String("mode", snap.Mode.String()),
						slog.String("stage", stage),
						slog.Bool("pending_confirm", snap.PendingConfirm),
						slog.Int("char_count", len([]rune(snap.Text))),
						slog.String("error_code", errCode),
					)
				}
				syncHotkeyPicking()
				if (plan.VisChanged || plan.PendingChanged) && syncFloatPillFn != nil {
					syncFloatPillFn()
				}
				if (plan.VisChanged || plan.ActiveChanged) && rebuildTrayFn != nil {
					mygo.RunOnMain(rebuildTrayFn)
				}
				if hudWin != nil {
					hudWin.Update(func() {
						act, ok := overlayCoord.ResolveHudWindow(plan.Seq, hudWin.IsVisible())
						if !ok {
							return
						}
						hudState.Apply(act.Snap)
						if act.UpdateIgnoreMouse {
							hudWin.SetIgnoreMouseEvents(act.IgnoreMouse)
						}
						if act.Show {
							var anchor *mygo.Rectangle
							cfgMu.Lock()
							useFloatAnchor := cfg.AlwaysShowFloat
							cfgMu.Unlock()
							if useFloatAnchor && floatWin != nil {
								b := floatWin.Bounds()
								if b.Width > 0 && b.Height > 0 {
									anchor = &b
								}
							}
							vkui.PositionHudWindowNear(hudWin, anchor)
							hudWin.ShowInactive()
						} else if act.Hide {
							hudWin.Hide()
						}
					})
				}
				if snap.PendingConfirm && strings.TrimSpace(snap.Text) != "" {
					recentPlain.Add(snap.Text, "pending")
					if rebuildTrayFn != nil {
						mygo.RunOnMain(rebuildTrayFn)
					}
				}
				if settingsWin != nil && snap.Text != "" {
					settingsWin.Update(func() {
						settingsState.TryText.Set(snap.Text)
					})
				}
			},
			OnPick: func(snap controller.PickSnapshot) {
				plan := overlayCoord.OnPick(snap)
				if !plan.Accepted {
					return
				}
				if plan.VisChanged {
					stage := "hidden"
					if plan.Show {
						stage = "visible"
					}
					appLog.Info("pick_transition",
						slog.String("stage", stage),
						slog.Int("providers", len(snap.Rows)),
					)
				}
				syncHotkeyPicking()
				if plan.VisChanged && syncFloatPillFn != nil {
					syncFloatPillFn()
				}
				if pickWin == nil {
					return
				}
				if plan.NeedCaret {
					caret, hasCaret := backend.Caret()
					overlayCoord.SetPickCaret(plan.VisEpoch, caret, hasCaret)
				}
				pickWin.Update(func() {
					act, ok := overlayCoord.ResolvePickWindow(plan.Seq, pickWin.IsVisible())
					if !ok {
						return
					}
					pickState.Apply(act.Snap)
					if act.Show {
						caret, hasCaret := act.Caret, act.HasCaret
						if !act.CaretReady {
							caret, hasCaret = backend.Caret()
							overlayCoord.SetPickCaret(act.VisEpoch, caret, hasCaret)
						}
						vkui.PositionPickWindow(pickWin, caret, hasCaret, act.RowCount)
						pickWin.ShowInactive()
					} else if act.RowCountChanged {
						vkui.PositionPickWindow(pickWin, act.Caret, act.HasCaret, act.RowCount)
					} else if act.Hide {
						pickWin.Hide()
					}
				})
			},
			OnCompare: func(rows []controller.CandidateRow) {
				allDone := len(rows) > 0
				for _, r := range rows {
					if r.State == controller.RowListen || r.State == controller.RowWait {
						allDone = false
						break
					}
				}
				overlayCoord.SetCompareActive(len(rows) > 0 && !allDone)
				syncHotkeyPicking()
				if settingsWin == nil {
					return
				}
				settingsWin.Update(func() {
					settingsState.CompareRows.Set(rows)
					if allDone {
						settingsState.Comparing.Set(false)
					}
				})
			},
			OnUtterance: func(out controller.UtteranceOutcome) {
				logUtteranceOutcome(appLog, out)
				if strings.TrimSpace(out.Text) != "" {
					recentPlain.Add(out.Text, out.Status)
					if rebuildTrayFn != nil {
						mygo.RunOnMain(rebuildTrayFn)
					}
				}
				if statsStore == nil {
					return
				}
				statsStore.Record(stats.UtteranceRecord{
					Mode:       out.Mode.String(),
					Status:     out.Status,
					ErrorCode:  out.ErrorCode,
					DurationMS: out.DurationMS,
					LatencyMS:  out.LatencyMS,
					Provider:   out.ProviderID,
					TargetApp:  out.TargetApp,
					Text:       out.Text,
				})
				if settingsWin != nil && settingsState.ActivePage.Peek() == vkui.PageStats {
					go func() {
						fCtx, cancel := context.WithTimeout(appCtx, 500*time.Millisecond)
						_ = statsStore.Flush(fCtx)
						cancel()
						refreshStatsUI("")
					}()
				}
			},
			OnChime: func(ev audio.SoundEvent) {
				soundMu.Lock()
				sp := soundPlayer
				soundMu.Unlock()
				if sp != nil {
					sp.Play(ev)
				}
			},
			OnCandidateChosen: func(providerID, text string) {
				cfgMu.Lock()
				if cfg.PickCounts == nil {
					cfg.PickCounts = map[string]int{}
				}
				cfg.PickCounts[providerID]++
				pid := providerID
				cfg.LastPick = &pid
				savedCfg := cfg
				cfgMu.Unlock()
				_ = settings.SaveSettings(dataDir, savedCfg)
				if settingsWin != nil && text != "" {
					settingsWin.Update(func() {
						settingsState.TryText.Set(text)
					})
				}
			},
		},
	})
	defer ctl.Shutdown()

	// Dedicated async hotkey event queue so WH_KEYBOARD_LL / CGEventTap callbacks return in <30us
	// and NEVER stall or get unhooked by OS LowLevelHooksTimeout during mic open or TLS handshakes!
	hotEventCh := make(chan platform.HotEvent, 128)
	var pausedAtomic atomic.Bool

	hudState.OnConfirmPending = func() {
		go func() {
			_ = ctl.ConfirmPendingCommit(appCtx)
		}()
	}
	hudState.OnDismissPending = func() {
		ctl.DismissPendingCommit()
	}
	hudState.OnCancel = func() {
		ctl.CancelSession()
	}

	applyAndSaveSettings := func(mut func(*settings.Settings)) {
		cfgMu.Lock()
		mut(&cfg)
		cfg.Sanitize()
		snapCfg := cfg
		cfgMu.Unlock()

		_ = settings.SaveSettings(dataDir, snapCfg)
		capture.SetDeviceID(snapCfg.Mic)
		soundMu.Lock()
		if soundPlayer != nil {
			soundPlayer.SetEnabled(snapCfg.SoundEnabled)
		}
		soundMu.Unlock()
		ctl.UpdateSettings(buildControllerSettings(snapCfg))
		if hm != nil {
			hm.SetConfig(buildHotkeyConfigFromSettings(snapCfg))
		}
		if syncFloatPillFn != nil {
			syncFloatPillFn()
		}
		if rebuildTrayFn != nil {
			mygo.RunOnMain(rebuildTrayFn)
		}
	}

	enqueueDeepLink := func(spec ipc.DeepLinkSpec) {
		slug := filepath.Base(spec.Repo)
		manifest := &vktypes.PluginManifest{
			ID:        slug,
			Name:      spec.Repo,
			Version:   spec.Ref,
			SourceURL: "https://github.com/" + spec.Repo,
			SHA256:    spec.SHA256,
			Permissions: []vktypes.PluginPermission{
				{Kind: "source", Target: spec.Repo + "@" + spec.Ref, Reason: "从 GitHub Release 下载并验证 SHA-256 WASM 插件"},
			},
		}
		if settingsWin != nil {
			settingsWin.Update(func() {
				settingsState.PendingPlugin.Set(manifest)
				settingsState.ActivePage.Set(vkui.PagePlugins)
				settingsWin.Show()
				settingsWin.Focus()
			})
		}
	}

	// Register full IPC server for vkctl & automated real-machine diagnostics.
	ipcSrv := ipc.NewServer(dataDir)
	ipcSrv.Register(ipc.MethodSessionToggle, func(ctx context.Context, _ json.RawMessage) (any, error) {
		if ctl.IsRecording() {
			err := ctl.StopRecording(ctx)
			return map[string]any{"recording": false, "mode": ctl.Mode().String()}, err
		}
		err := ctl.StartSession(appCtx, true)
		return map[string]any{"recording": err == nil, "mode": ctl.Mode().String()}, err
	})
	ipcSrv.Register(ipc.MethodSessionStart, func(_ context.Context, _ json.RawMessage) (any, error) {
		err := ctl.StartSession(appCtx, true)
		return map[string]any{"recording": err == nil, "mode": ctl.Mode().String()}, err
	})
	ipcSrv.Register(ipc.MethodSessionStop, func(ctx context.Context, _ json.RawMessage) (any, error) {
		err := ctl.StopRecording(ctx)
		return map[string]any{"recording": false, "mode": ctl.Mode().String()}, err
	})
	ipcSrv.Register(ipc.MethodSessionSetChannel, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p ipc.SetChannelParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		ch := strings.TrimSpace(p.Channel)
		if ch == "" {
			return nil, errors.New("channel cannot be empty")
		}
		applyAndSaveSettings(func(s *settings.Settings) {
			s.Channel = ch
			if len(p.Multi) >= 2 {
				s.Multi = append([]string(nil), p.Multi...)
			}
		})
		if settingsWin != nil {
			settingsWin.Update(func() {
				settingsState.ActiveEngine.Set(ch)
				if len(p.Multi) >= 2 {
					settingsState.MultiChannels.Set(append([]string(nil), p.Multi...))
				}
			})
		}
		return map[string]any{"channel": ch, "pick_mode": ch == "all"}, nil
	})
	ipcSrv.Register(ipc.MethodSessionSimHot, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p ipc.SimHotParams
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		switch strings.ToLower(strings.TrimSpace(p.Action)) {
		case "hold":
			holdDur := time.Duration(p.HoldMS) * time.Millisecond
			if holdDur <= 0 {
				holdDur = 600 * time.Millisecond
			}
			hotEventCh <- platform.HotEvent{Kind: platform.HotPress}
			hotEventCh <- platform.HotEvent{Kind: platform.HotLongPress}
			go func() {
				time.Sleep(holdDur)
				hotEventCh <- platform.HotEvent{Kind: platform.HotRelease}
			}()
			return map[string]any{"simulated": "hold", "hold_ms": holdDur.Milliseconds()}, nil
		case "escape", "esc":
			hotEventCh <- platform.HotEvent{Kind: platform.HotEscape}
			return map[string]any{"simulated": "escape"}, nil
		case "cancel":
			hotEventCh <- platform.HotEvent{Kind: platform.HotCancel}
			return map[string]any{"simulated": "cancel"}, nil
		default:
			hotEventCh <- platform.HotEvent{Kind: platform.HotTap}
			return map[string]any{"simulated": "tap"}, nil
		}
	})
	ipcSrv.Register(ipc.MethodSessionPick, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p ipc.PickParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var sp platform.Special
		switch strings.ToLower(strings.TrimSpace(p.Key)) {
		case "up":
			sp = platform.SpecialUp
		case "down":
			sp = platform.SpecialDown
		case "tab":
			sp = platform.SpecialTab
		case "enter", "return":
			sp = platform.SpecialEnter
		case "esc", "escape":
			sp = platform.SpecialEscape
		case "1", "2", "3", "4", "5", "6", "7", "8", "9":
			sp = platform.SpecialDigit0 + platform.Special(p.Key[0]-'0')
		default:
			return nil, fmt.Errorf("unsupported pick key %q", p.Key)
		}
		err := ctl.HandlePickKey(ctx, sp)
		return map[string]any{"mode": ctl.Mode().String(), "selected": ctl.SelectedIndex()}, err
	})
	ipcSrv.Register(ipc.MethodSessionTestWAV, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p ipc.TestWAVParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		cfgMu.Lock()
		ch := cfg.Channel
		multi := append([]string(nil), cfg.Multi...)
		cfgMu.Unlock()
		if p.Channel != "" {
			ch = p.Channel
		}
		provCSV := ch
		if ch == "all" {
			provCSV = strings.Join(multi, ",")
		}
		var e2e diagControllerE2EResult
		if err := runControllerE2EProbe(dataDir, p.WAVPath, provCSV, &e2e); err != nil {
			return e2e, err
		}
		return e2e, nil
	})
	ipcSrv.Register(ipc.MethodSessionCommitPending, func(ctx context.Context, _ json.RawMessage) (any, error) {
		txt := ctl.PendingTranscript()
		if err := ctl.ConfirmPendingCommit(ctx); err != nil {
			return map[string]any{"committed": false, "pending_text": ctl.PendingTranscript()}, err
		}
		return map[string]any{"committed": txt != "", "text": txt}, nil
	})
	ipcSrv.Register(ipc.MethodSessionDismissPending, func(_ context.Context, _ json.RawMessage) (any, error) {
		had := ctl.PendingTranscript() != ""
		ctl.DismissPendingCommit()
		return map[string]any{"dismissed": had}, nil
	})
	ipcSrv.Register(ipc.MethodMicList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mics, err := audio.ListMicrophones()
		cfgMu.Lock()
		curMic := cfg.Mic
		cfgMu.Unlock()
		return map[string]any{
			"configured_mic": curMic,
			"active_device":  capture.ActiveDeviceID(),
			"microphones":    mics,
		}, err
	})
	ipcSrv.Register(ipc.MethodSettingsSetMic, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p ipc.SetMicParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		target := strings.TrimSpace(p.Mic)
		resolvedName := "系统默认麦克风"
		if strings.EqualFold(target, "default") || target == "" {
			target = ""
		} else if dev, ok := audio.ResolveMicrophone(target); ok {
			target = dev.ID
			resolvedName = dev.Name
		} else {
			return nil, fmt.Errorf("microphone %q not found (run 'vkctl mics' to list)", p.Mic)
		}
		applyAndSaveSettings(func(s *settings.Settings) {
			s.Mic = target
		})
		if settingsWin != nil {
			settingsWin.Update(func() {
				settingsState.SelectedMicID.Set(target)
				settingsState.SelectedMic.Set(resolvedName)
			})
		}
		return map[string]any{"mic": target, "name": resolvedName}, nil
	})
	ipcSrv.Register(ipc.MethodSessionStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		pt := ctl.PendingTranscript()
		mics, _ := audio.ListMicrophones()
		cfgMu.Lock()
		curCfg := cfg
		cfgMu.Unlock()
		return map[string]any{
			"version":             AppVersion,
			"commit":              appCommit,
			"boot_id":             appLog.BootID(),
			"pid":                 os.Getpid(),
			"uptime_sec":          int64(time.Since(bootTime).Seconds()),
			"log_path":            appLog.LogPath(),
			"last_abnormal_exit":  appLog.LastAbnormalExit(),
			"dropped_events": map[string]uint64{
				"log":         appLog.Dropped(),
				"hot_event":   hotEventDropped.Load(),
				"replay":      replayDropped.Load(),
				"audio_frame": capture.DroppedFrames(),
			},
			"os":                  runtime.GOOS,
			"arch":                runtime.GOARCH,
			"mode":                ctl.Mode().String(),
			"recording":           ctl.IsRecording(),
			"paused":              pausedAtomic.Load(),
			"channel":             curCfg.Channel,
			"multi":               curCfg.Multi,
			"pick_mode":           curCfg.Channel == "all",
			"streaming":           curCfg.Streaming,
			"live_text":           curCfg.LiveText,
			"silence_stop":        curCfg.SilenceStop,
			"hold_key":            curCfg.HoldDisplayName(),
			"tap_key":             curCfg.TapDisplayName(),
			"hook_installed":      platform.IsHotkeyHookActive(),
			"elevated":            platform.IsProcessElevated(),
			"configured_mic":      curCfg.Mic,
			"microphone_count":    len(mics),
			"rows":                ctl.Rows(),
			"selected":            ctl.SelectedIndex(),
			"focus_change_action": curCfg.FocusChangeAction,
			"voice_privacy_mode":  curCfg.VoicePrivacyMode,
			"history_enabled":     curCfg.HistoryEnabled,
			"pending_confirm":     pt != "",
			"pending_text":        pt,
			"last_error":          ctl.LastError(),
		}, nil
	})
	ipcSrv.Register(ipc.MethodStatsSummary, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if statsStore == nil {
			return stats.StatsSummary{Period: "7d"}, nil
		}
		var p ipc.StatsSummaryParams
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		_ = statsStore.Flush(ctx)
		return statsStore.Summary(p.Period), nil
	})
	ipcSrv.Register(ipc.MethodHistoryList, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if statsStore == nil {
			return []stats.UtteranceRecord{}, nil
		}
		var p ipc.HistoryListParams
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		if p.Limit <= 0 {
			p.Limit = 30
		}
		_ = statsStore.Flush(ctx)
		recs := statsStore.Recent(p.Limit)
		if recs == nil {
			recs = []stats.UtteranceRecord{}
		}
		return recs, nil
	})
	ipcSrv.Register(ipc.MethodHistoryClear, func(_ context.Context, raw json.RawMessage) (any, error) {
		if statsStore == nil {
			return map[string]any{"cleared": false}, nil
		}
		var p ipc.HistoryClearParams
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		if err := statsStore.Clear(p.ClearStats); err != nil {
			return nil, err
		}
		refreshStatsUI("")
		return map[string]any{"cleared": true, "clear_stats": p.ClearStats}, nil
	})
	reloadFn := func(_ context.Context, _ json.RawMessage) (any, error) {
		if latestCfg, lerr := settings.LoadSettings(dataDir); lerr == nil {
			cfgMu.Lock()
			cfg = latestCfg
			cfgMu.Unlock()
			capture.SetDeviceID(latestCfg.Mic)
			ctl.UpdateSettings(buildControllerSettings(latestCfg))
			if statsStore != nil {
				statsStore.SetOptions(latestCfg.HistoryEnabled, latestCfg.HistoryLimit)
			}
			if hm != nil {
				hm.SetConfig(buildHotkeyConfigFromSettings(latestCfg))
			}
			if settingsWin != nil {
				settingsWin.Update(func() {
					settingsState.FocusChangeAction.Set(latestCfg.FocusChangeAction)
					settingsState.VoicePrivacyMode.Set(latestCfg.VoicePrivacyMode)
					settingsState.HistoryEnabled.Set(latestCfg.HistoryEnabled)
				})
			}
		}
		cfgMu.Lock()
		curCfg := cfg
		cfgMu.Unlock()
		pList, cInfos, wList := loadAllProviders(curCfg)
		cfgMu.Lock()
		chanInfos = cInfos
		cfgMu.Unlock()
		ctl.SetProviders(pList)
		if settingsWin != nil {
			settingsWin.Update(func() {
				settingsState.Plugins.Set(wList)
			})
		}
		if syncFloatPillFn != nil {
			syncFloatPillFn()
		}
		if rebuildTrayFn != nil {
			mygo.RunOnMain(rebuildTrayFn)
		}
		appLog.Info("config_reloaded",
			slog.Bool("reloaded", true),
			slog.Int("providers", len(pList)),
			slog.Uint64("log_dropped", appLog.Dropped()),
			slog.Uint64("hot_dropped", hotEventDropped.Load()),
			slog.Uint64("replay_dropped", replayDropped.Load()),
			slog.Uint64("audio_dropped", capture.DroppedFrames()),
		)
		return map[string]any{"reloaded": true, "providers": len(pList)}, nil
	}
	ipcSrv.Register(ipc.MethodPluginReload, reloadFn)
	ipcSrv.Register(ipc.MethodPluginHotReload, reloadFn)
	ipcSrv.Register(ipc.MethodPluginInstallDeeplink, func(_ context.Context, raw json.RawMessage) (any, error) {
		var spec ipc.DeepLinkSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return nil, err
		}
		enqueueDeepLink(spec)
		return map[string]any{"queued": true}, nil
	})
	ipcSrv.Register(ipc.MethodDaemonQuit, func(_ context.Context, _ json.RawMessage) (any, error) {
		appQuitting.Store(true)
		appLog.RecordQuitIntent("ipc_quit")
		go func() {
			time.Sleep(40 * time.Millisecond)
			mygo.RunOnMain(func() {
				mygo.App.Quit()
			})
		}()
		return map[string]any{"quitting": true}, nil
	})
	ipcSrv.Register(ipc.MethodDaemonRestart, func(_ context.Context, _ json.RawMessage) (any, error) {
		exe, err := os.Executable()
		if err != nil {
			appLog.Error("restart_spawn_failed", slog.String("error_code", applog.ClassifyError(err)))
			return nil, err
		}
		for _, suf := range []string{".old.exe", ".bak.exe", "-old.exe", "-bak.exe"} {
			if strings.HasSuffix(strings.ToLower(exe), suf) {
				cand := exe[:len(exe)-len(suf)] + ".exe"
				if _, stErr := os.Stat(cand); stErr == nil {
					exe = cand
				}
				break
			}
		}
		spawnArgs := []string{"--tray-only", "--replace", "--data-dir", dataDir}
		if err := startReplacementProcess(exe, spawnArgs); err != nil {
			appLog.Error("restart_spawn_failed", slog.String("error_code", applog.ClassifyError(err)))
			return nil, fmt.Errorf("start replacement process: %w", err)
		}
		appQuitting.Store(true)
		appLog.RecordQuitIntent("ipc_restart")
		go func() {
			time.Sleep(60 * time.Millisecond)
			mygo.RunOnMain(func() {
				mygo.App.Quit()
			})
		}()
		return map[string]any{"restarting": true, "executable": exe}, nil
	})
	if err := ipcSrv.Start(appCtx); err != nil {
		appLog.Error("ipc_start_failed", slog.String("error_code", applog.ClassifyError(err)))
	}
	defer ipcSrv.Close()

	mygo.App.OnQuit(func() {
		appLog.MarkCleanShutdown(
			"app_quit",
			time.Since(bootTime),
			hotEventDropped.Load(),
			replayDropped.Load(),
			capture.DroppedFrames(),
		)
		appLog.Close(1500 * time.Millisecond)
	})

	mygo.App.OnOpenURL(func(rawURL string) {
		if spec, err := ipc.ParseDeepLink(rawURL); err == nil {
			enqueueDeepLink(spec)
		}
	})
	mygo.App.OnSecondInstance(func(secArgs []string, _ string) {
		if dl := extractDeepLinkArg(secArgs); dl != "" {
			if spec, err := ipc.ParseDeepLink(dl); err == nil {
				enqueueDeepLink(spec)
				return
			}
		}
		if settingsWin != nil {
			settingsWin.Update(func() {
				settingsWin.Show()
				settingsWin.Focus()
			})
		}
	})

	mygo.App.WhenReady(func() {
		appLog.SyncPostRunBaseline()
		appLog.Info("app_ready",
			slog.Bool("accessibility", backend.IsAccessibilityGranted()),
		)
		_ = mygo.App.RegisterURLScheme("voicekey")

		cfgMu.Lock()
		initSoundOn := cfg.SoundEnabled
		cfgMu.Unlock()
		soundMu.Lock()
		soundPlayer = audio.NewSoundCuePlayer(initSoundOn)
		soundMu.Unlock()

		hudOpts := vkui.HudWindowOptions()
		hudOpts.Hidden = true
		hudOpts.Content = ui.View(vkui.HudView(hudState))
		hudWin = mygo.NewWindow(hudOpts)
		hudWin.OnClose(func(e *mygo.CloseEvent) {
			if !shouldHideWindowOnClose(e != nil && e.Quitting, appQuitting.Load()) {
				return
			}
			e.PreventDefault()
			appLog.Warn("window_close_hidden", slog.String("window", "hud"))
			hudWin.Hide()
		})
		vkui.PositionHudWindow(hudWin)

		pickOpts := vkui.PickWindowOptions(len(cfg.Multi))
		pickOpts.Hidden = true
		pickOpts.Content = ui.View(vkui.PickView(pickState, func(idx int) {
			go func() {
				_ = ctl.ChooseCandidate(appCtx, idx)
			}()
		}, func() {
			go ctl.CancelSession()
		}))
		pickWin = mygo.NewWindow(pickOpts)
		pickWin.OnClose(func(e *mygo.CloseEvent) {
			if !shouldHideWindowOnClose(e != nil && e.Quitting, appQuitting.Load()) {
				return
			}
			e.PreventDefault()
			appLog.Warn("window_close_hidden", slog.String("window", "pick"))
			pickWin.Hide()
		})
		vkui.PositionPickWindow(pickWin, platform.CaretRect{}, false, len(cfg.Multi))

		floatState.Theme.Set(cfg.Theme)
		floatState.OnToggleDictation = func() {
			if pausedAtomic.Load() {
				pausedAtomic.Store(false)
				if hm != nil {
					hm.SetPaused(false)
				}
				if rebuildTrayFn != nil {
					rebuildTrayFn()
				}
			}
			go func() {
				if ctl.IsRecording() {
					_ = ctl.StopRecording(appCtx)
				} else if ctl.IsStopping() {
					ctl.CancelSession()
				} else {
					_ = ctl.StartSession(appCtx, true)
				}
			}()
		}
		floatState.OnCancel = func() {
			ctl.CancelSession()
		}
		floatState.OnOpenSettings = func() {
			if settingsWin != nil {
				settingsWin.Show()
				settingsWin.Focus()
				if syncMeterPreviewFn != nil {
					syncMeterPreviewFn()
				}
			}
		}
		floatState.OnHide = func() {
			applyAndSaveSettings(func(s *settings.Settings) {
				s.AlwaysShowFloat = false
			})
			if settingsWin != nil {
				settingsWin.Update(func() {
					settingsState.AlwaysShowFloat.Set(false)
				})
			}
		}
		floatOpts := vkui.FloatPillWindowOptions()
		floatOpts.Content = ui.View(vkui.FloatPillView(floatState))
		floatWin = mygo.NewWindow(floatOpts)
		floatWin.OnClose(func(e *mygo.CloseEvent) {
			if !shouldHideWindowOnClose(e != nil && e.Quitting, appQuitting.Load()) {
				return
			}
			e.PreventDefault()
			appLog.Warn("window_close_hidden", slog.String("window", "float"))
			floatWin.Hide()
		})
		cfgMu.Lock()
		initFX, initFY := cfg.FloatX, cfg.FloatY
		cfgMu.Unlock()
		vkui.PositionFloatPillWindowAt(floatWin, initFX, initFY)

		var floatMoveMu sync.Mutex
		var floatMoveTimer *time.Timer
		var ignoreFloatMoveUntil atomic.Int64
		markFloatProgrammaticMove := func() {
			ignoreFloatMoveUntil.Store(time.Now().Add(500 * time.Millisecond).UnixNano())
			floatMoveMu.Lock()
			if floatMoveTimer != nil {
				floatMoveTimer.Stop()
				floatMoveTimer = nil
			}
			floatMoveMu.Unlock()
		}
		floatWin.OnMove(func() {
			if !floatShownOnce.Load() || !floatWin.IsVisible() {
				return
			}
			if time.Now().UnixNano() < ignoreFloatMoveUntil.Load() {
				return
			}
			b := floatWin.Bounds()
			if b.Width <= 0 || b.Height <= 0 || b.X <= -10000 || b.Y <= -10000 {
				return
			}
			x, y := b.X, b.Y
			floatMoveMu.Lock()
			if floatMoveTimer != nil {
				floatMoveTimer.Stop()
			}
			floatMoveTimer = time.AfterFunc(350*time.Millisecond, func() {
				if time.Now().UnixNano() < ignoreFloatMoveUntil.Load() {
					return
				}
				cfgMu.Lock()
				px, py := x, y
				cfg.FloatX = &px
				cfg.FloatY = &py
				snapCfg := cfg
				cfgMu.Unlock()
				_ = settings.SaveSettings(dataDir, snapCfg)
			})
			floatMoveMu.Unlock()
		})

		syncFloatPillFn = func() {
			if floatWin == nil {
				return
			}
			cfgMu.Lock()
			show := cfg.AlwaysShowFloat
			chID := cfg.Channel
			fx, fy := cfg.FloatX, cfg.FloatY
			th := cfg.Theme
			infosSnap := append([]vktypes.ChannelInfo(nil), chanInfos...)
			cfgMu.Unlock()
			seq := overlayCoord.RequestFloatSync(show)
			p := pausedAtomic.Load()
			rec := ctl.IsRecording()
			proc := ctl.IsStopping()
			chLabel := chID
			for _, ci := range infosSnap {
				if ci.ID == chID {
					chLabel = ci.Name
					break
				}
			}
			if chID == "all" {
				chLabel = "多渠道 Pick"
			} else if chID == "group/default" {
				chLabel = "智能容灾"
			}
			floatWin.Update(func() {
				act, ok := overlayCoord.ResolveFloatWindow(seq, floatWin.IsVisible())
				if !ok {
					return
				}
				floatState.ChannelLabel.Set(chLabel)
				floatState.Paused.Set(p)
				floatState.Recording.Set(rec)
				floatState.Processing.Set(proc)
				floatState.Theme.Set(th)
				if act.Show {
					if floatShownOnce.CompareAndSwap(false, true) {
						markFloatProgrammaticMove()
						vkui.PositionFloatPillWindowAt(floatWin, fx, fy)
					}
					floatWin.ShowInactive()
				} else if act.Hide {
					floatWin.Hide()
				}
			})
		}
		syncFloatPillFn()

		// Background live microphone level meter ONLY when Settings is visible on Audio / Onboarding Step 2
		// and no active dictation session is using capture!
		var meterMu sync.Mutex
		var meterCap *audio.MyGoCapture
		stopMeter := func() {
			meterMu.Lock()
			mc := meterCap
			meterCap = nil
			meterMu.Unlock()
			if mc != nil {
				_ = mc.Stop()
			}
			if settingsWin != nil {
				settingsWin.Update(func() {
					settingsState.MicLevel.Set(0)
				})
			}
		}
		syncMeterPreviewFn = func() {
			if settingsWin == nil || !settingsWin.IsVisible() || ctl.IsRecording() || ctl.Mode() != controller.ModeIdle {
				stopMeter()
				return
			}
			page := settingsState.ActivePage.Peek()
			need := page == vkui.PageAudio || (page == vkui.PageOnboarding && settingsState.OnboardingStep.Peek() == 1)
			if !need {
				stopMeter()
				return
			}
			meterMu.Lock()
			if meterCap != nil {
				meterMu.Unlock()
				return
			}
			cfgMu.Lock()
			micID := cfg.Mic
			cfgMu.Unlock()
			mc := audio.NewMyGoCapture(micID)
			meterCap = mc
			meterMu.Unlock()

			go func() {
				meterMu.Lock()
				stale := meterCap != mc || ctl.IsRecording() || ctl.Mode() != controller.ModeIdle
				meterMu.Unlock()
				if stale {
					return
				}
				var lastUI time.Time
				if err := mc.Start(appCtx, func(_ []int16, lvl float32) {
					if ctl.IsRecording() || ctl.Mode() != controller.ModeIdle {
						go func() {
							stopMeter()
							_ = mc.Stop()
						}()
						return
					}
					if time.Since(lastUI) >= 45*time.Millisecond && settingsWin != nil {
						lastUI = time.Now()
						settingsWin.Update(func() {
							settingsState.MicLevel.Set(lvl)
						})
					}
				}); err != nil {
					meterMu.Lock()
					if meterCap == mc {
						meterCap = nil
					}
					meterMu.Unlock()
				}
			}()
		}

		// Wire EVERY SettingsState callback to live persistence, Controller, HotkeyMachine, and Tray!
		settingsState.OnPageChanged = func(page vkui.SettingsPage) {
			if hm != nil {
				hm.SetRecording(false, false)
			}
			settingsState.RecordingHotkey.Set("")
			syncMeterPreviewFn()
			if page == vkui.PageStats {
				refreshStatsUI("")
			}
		}
		settingsState.OnRefreshStats = func(period string) {
			if statsStore != nil {
				fCtx, cancel := context.WithTimeout(appCtx, 500*time.Millisecond)
				_ = statsStore.Flush(fCtx)
				cancel()
			}
			refreshStatsUI(period)
		}
		settingsState.OnClearHistory = func(clearStats bool) {
			if statsStore != nil {
				_ = statsStore.Clear(clearStats)
			}
			refreshStatsUI("")
		}
		settingsState.OnSelectEngine = func(id string) {
			applyAndSaveSettings(func(s *settings.Settings) {
				s.Channel = id
			})
		}
		settingsState.OnMultiChannelsChange = func(ids []string) {
			applyAndSaveSettings(func(s *settings.Settings) {
				s.Multi = append([]string(nil), ids...)
			})
			_, _ = reloadFn(appCtx, nil)
		}
		settingsState.OnSettingsSync = func() {
			applyAndSaveSettings(func(s *settings.Settings) {
				s.Channel = settingsState.ActiveEngine.Peek()
				s.Streaming = settingsState.StreamTyping.Peek()
				s.LiveText = settingsState.LiveText.Peek()
				s.SilenceStop = settingsState.SilenceStop.Peek()
				s.Silence = settingsState.PostSpeechSeconds.Peek()
				s.SoundEnabled = settingsState.SoundEnabled.Peek()
				s.LowerSystemVolume = settingsState.VolumeDucking.Peek()
				s.LowerSystemVolumePercent = int(settingsState.VolumeReduction.Peek())
				s.VoicePrivacyMode = settingsState.VoicePrivacyMode.Peek()
				s.ForcePasteWithoutTarget = settingsState.PasteFallback.Peek()
				s.StripPunctuation = settingsState.StripPunctuation.Peek()
				s.AddTrailingSpace = settingsState.AddTrailing.Peek()
				s.FocusChangeAction = settingsState.FocusChangeAction.Peek()
				s.HistoryEnabled = settingsState.HistoryEnabled.Peek()
				if statsStore != nil {
					statsStore.SetOptions(s.HistoryEnabled, s.HistoryLimit)
				}
				if settingsState.JevEnabled.Peek() {
					if s.Jev.Mode == jev.ModeOff {
						s.Jev.Mode = jev.ModeOfficial
					}
				} else {
					s.Jev.Mode = jev.ModeOff
				}
				s.Jev.SelectionWaitMS = uint64(settingsState.JevWaitMS.Peek())
				s.Jev.SelectionThreshold = jev.SelectionThreshold(settingsState.JevThreshold.Peek())
			})
		}
		settingsState.OnSelectHoldPreset = func(holdID, holdName string) {
			if hm != nil {
				hm.SetRecording(false, false)
			}
			applyAndSaveSettings(func(s *settings.Settings) {
				s.HoldKey = holdID
				s.HoldCombo = nil
			})
			settingsState.HoldKeyName.Set(holdName)
		}
		settingsState.OnStartRecordHotkey = func(isHold bool) {
			if hm != nil {
				hm.SetRecording(true, isHold)
			}
		}
		settingsState.OnCancelRecordHotkey = func() {
			if hm != nil {
				hm.SetRecording(false, false)
			}
		}
		settingsState.OnSelectMic = func(deviceID, _ string) {
			stopMeter()
			applyAndSaveSettings(func(s *settings.Settings) {
				s.Mic = deviceID
			})
			syncMeterPreviewFn()
		}
		settingsState.OnRefreshMics = func() {
			if mics, merr := audio.ListMicrophones(); merr == nil {
				cfgMu.Lock()
				trayMics = mics
				cfgMu.Unlock()
				settingsState.AvailableMics.Set(mics)
				if rebuildTrayFn != nil {
					rebuildTrayFn()
				}
			}
			stopMeter()
			syncMeterPreviewFn()
		}
		settingsState.OnPreviewSound = func() {
			soundMu.Lock()
			sp := soundPlayer
			soundMu.Unlock()
			if sp != nil {
				wasOn := sp.Enabled()
				sp.SetEnabled(true)
				sp.Play(audio.SoundStart)
				if !wasOn {
					time.AfterFunc(200*time.Millisecond, func() {
						sp.SetEnabled(settingsState.SoundEnabled.Peek())
					})
				}
			}
		}
		settingsState.OnRequestPermission = func() {
			granted := backend.RequestAccessibility()
			settingsState.PermGranted.Set(granted)
		}
		settingsState.OnCheckPermission = func() {
			settingsState.PermGranted.Set(backend.IsAccessibilityGranted())
		}
		go func() {
			ticker := time.NewTicker(1500 * time.Millisecond)
			defer ticker.Stop()
			lastGranted := backend.IsAccessibilityGranted()
			for {
				select {
				case <-appCtx.Done():
					return
				case <-ticker.C:
					granted := backend.IsAccessibilityGranted()
					if granted == lastGranted {
						continue
					}
					lastGranted = granted
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.PermGranted.Set(granted)
						})
					}
					if rebuildTrayFn != nil {
						mygo.RunOnMain(rebuildTrayFn)
					}
				}
			}
		}()
		settingsState.OnCompleteOnboarding = func() {
			stopMeter()
			applyAndSaveSettings(func(s *settings.Settings) {
				s.Onboarded = true
			})
		}
		settingsState.OnOpenAtLoginChanged = func(open bool) {
			_ = mygo.App.SetOpenAtLogin(open)
			applyAndSaveSettings(func(s *settings.Settings) {
				s.Autostart = open
			})
		}
		settingsState.OnAlwaysShowFloatChanged = func(show bool) {
			cfgMu.Lock()
			same := cfg.AlwaysShowFloat == show
			cfgMu.Unlock()
			if same {
				return
			}
			applyAndSaveSettings(func(s *settings.Settings) {
				s.AlwaysShowFloat = show
			})
			if rebuildTrayFn != nil {
				mygo.RunOnMain(rebuildTrayFn)
			}
		}
		settingsState.OnThemeChanged = func(th string) {
			applyAndSaveSettings(func(s *settings.Settings) {
				s.Theme = th
			})
			if hudWin != nil {
				hudWin.Update(func() {
					hudState.Theme.Set(th)
				})
			}
		}
		settingsState.OnStartCompare = func() {
			stopMeter()
			settingsState.Comparing.Set(true)
			go func() {
				if err := ctl.StartCompare(appCtx, nil); err != nil && settingsWin != nil {
					settingsWin.Update(func() {
						settingsState.Comparing.Set(false)
					})
				}
			}()
		}
		settingsState.OnStopCompare = func() {
			settingsState.Comparing.Set(false)
			go func() {
				_ = ctl.StopRecording(appCtx)
			}()
		}
		settingsState.OnSaveCookie = func(accountID, cookie string) {
			_ = accStore.Set(accountID, cookie)
			if accountID == "qwenapp" {
				ok := accStore.Has(settings.QwenAppLogin)
				settingsState.QwenApp.LoggedIn.Set(ok)
				if ok {
					settingsState.QwenApp.Status.Set("已保存并验证 Cookie")
				} else {
					settingsState.QwenApp.Status.Set("缺少 tongyi_sso_ticket")
				}
			} else if accountID == "bageshuo" {
				ok := accStore.Has(settings.BageshuoLogin)
				settingsState.Bageshuo.LoggedIn.Set(ok)
				if ok {
					settingsState.Bageshuo.Status.Set("已保存并验证 Cookie")
				} else {
					settingsState.Bageshuo.Status.Set("缺少必需 Cookie")
				}
			}
			_, _ = reloadFn(appCtx, nil)
		}
		settingsState.OnOpenWebLogin = func(acc *vkui.AccountState) {
			if acc == nil {
				return
			}
			loginURL := settings.QwenAppLogin.Page
			if acc.ID == "bageshuo" {
				loginURL = settings.BageshuoLogin.Page
			}
			stopPoll := make(chan struct{})
			loginWin := mygo.NewWindow(mygo.WindowOptions{
				Title:  "登录 " + acc.Name,
				URL:    loginURL,
				Width:  480,
				Height: 720,
			})
			loginWin.OnClosed(func() {
				close(stopPoll)
			})
			go func() {
				vkui.PollAccountCookies(acc, stopPoll, time.Second)
				if cVal := acc.Cookie.Peek(); cVal != "" {
					_ = accStore.Set(acc.ID, cVal)
					_, _ = reloadFn(appCtx, nil)
					loginWin.Update(func() { loginWin.Close() })
				}
			}()
		}
		settingsState.OnInstallPlugin = func(repo string) {
			go func() {
				_ = pluginmgr.RunPluginCLI(appCtx, []string{"add", "--yes", repo}, pluginmgr.CLIOptions{DataDir: dataDir})
				_, _ = reloadFn(appCtx, nil)
			}()
		}
		settingsState.OnApproveDeepLink = func(m vktypes.PluginManifest) {
			go func() {
				repo := strings.TrimPrefix(m.SourceURL, "https://github.com/")
				if repo == "" || repo == m.SourceURL {
					repo = m.Name
				}
				addArgs := []string{"add", "--github", "--yes", repo}
				if m.Version != "" {
					addArgs = append(addArgs, "--ref", m.Version)
				}
				if m.SHA256 != "" {
					addArgs = append(addArgs, "--sha256", m.SHA256)
				}
				_ = pluginmgr.RunPluginCLI(appCtx, addArgs, pluginmgr.CLIOptions{DataDir: dataDir})
				_, _ = reloadFn(appCtx, nil)
			}()
		}
		settingsState.OnTogglePlugin = func(id string, enabled bool) {
			_ = pluginStore.SetEnabled(id, enabled)
			_, _ = reloadFn(appCtx, nil)
		}
		settingsState.OnRemovePlugin = func(id string) {
			_ = pluginStore.Remove(id)
			_, _ = reloadFn(appCtx, nil)
		}

		setOpts := vkui.SettingsWindowOptions()
		setOpts.Hidden = cfg.Onboarded || trayOnlyFlag
		setOpts.Content = ui.View(vkui.SettingsView(settingsState))
		settingsWin = mygo.NewWindow(setOpts)
		settingsWin.OnClose(func(e *mygo.CloseEvent) {
			if !shouldHideWindowOnClose(e != nil && e.Quitting, appQuitting.Load()) {
				return
			}
			e.PreventDefault()
			appLog.Info("window_close_hidden", slog.String("window", "settings"))
			stopMeter()
			if hm != nil {
				hm.SetRecording(false, false)
			}
			settingsState.RecordingHotkey.Set("")
			if ctl.Mode() == controller.ModeCompare {
				ctl.CancelSession()
				settingsState.Comparing.Set(false)
			}
			settingsWin.Hide()
		})

		var tray *mygo.Tray
		makeTrayCallbacks := func() vkui.TrayCallbacks {
			return vkui.TrayCallbacks{
				OnSelectChannel: func(id string) {
					applyAndSaveSettings(func(s *settings.Settings) {
						s.Channel = id
					})
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.ActiveEngine.Set(id)
						})
					}
				},
				OnSelectMic: func(deviceID, deviceName string) {
					stopMeter()
					applyAndSaveSettings(func(s *settings.Settings) {
						s.Mic = deviceID
					})
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.SelectedMicID.Set(deviceID)
							settingsState.SelectedMic.Set(deviceName)
						})
					}
					syncMeterPreviewFn()
				},
				AlwaysShowFloat: func() bool {
					cfgMu.Lock()
					defer cfgMu.Unlock()
					return cfg.AlwaysShowFloat
				}(),
				OnToggleFloat: func(show bool) {
					applyAndSaveSettings(func(s *settings.Settings) {
						s.AlwaysShowFloat = show
					})
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.AlwaysShowFloat.Set(show)
						})
					}
				},
				OnResetFloatPos: func() {
					applyAndSaveSettings(func(s *settings.Settings) {
						s.FloatX = nil
						s.FloatY = nil
						s.AlwaysShowFloat = true
					})
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.AlwaysShowFloat.Set(true)
						})
					}
					if floatWin != nil {
						markFloatProgrammaticMove()
						floatWin.Update(func() {
							vkui.PositionFloatPillWindow(floatWin)
							floatShownOnce.Store(true)
						})
						if syncFloatPillFn != nil {
							syncFloatPillFn()
						}
					}
				},
				CanCancel: ctl.IsRecording() || ctl.Mode() != controller.ModeIdle,
				OnCancelSession: func() {
					ctl.CancelSession()
				},
				LastTranscript: func() string {
					if t := strings.TrimSpace(ctl.LastTranscript()); t != "" {
						return t
					}
					return recentPlain.Latest()
				}(),
				OnCopyLastTranscript: func() {
					txt := strings.TrimSpace(ctl.LastTranscript())
					if txt == "" {
						txt = recentPlain.Latest()
					}
					if txt != "" {
						go func() { _ = copyTextToClipboard(txt) }()
					}
				},
				RecentTranscripts: func() []vkui.TrayTranscriptItem {
					entries := recentPlain.Entries()
					out := make([]vkui.TrayTranscriptItem, 0, len(entries))
					for i, e := range entries {
						out = append(out, vkui.TrayTranscriptItem{
							Label: formatTrayTranscriptLabel(i, e),
							Text:  e.Text,
						})
					}
					return out
				}(),
				OnCopyTranscript: func(txt string) {
					if strings.TrimSpace(txt) != "" {
						go func() { _ = copyTextToClipboard(txt) }()
					}
				},
				OnOpenRecentFile: func() {
					_ = recentPlain.EnsureFile()
					go func() { _ = openFileInEditor(recentPlain.Path()) }()
				},
				OnClearRecent: func() {
					_ = recentPlain.Clear()
					if rebuildTrayFn != nil {
						mygo.RunOnMain(rebuildTrayFn)
					}
				},
				HookMissing: !backend.IsAccessibilityGranted(),
				OnOpenOnboarding: func() {
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.ActivePage.Set(vkui.PageOnboarding)
							settingsState.OnboardingStep.Set(0)
						})
						settingsWin.Show()
						settingsWin.Focus()
					}
				},
				OnTogglePause: func(p bool) {
					pausedAtomic.Store(p)
					if hm != nil {
						hm.SetPaused(p)
					}
					if syncFloatPillFn != nil {
						syncFloatPillFn()
					}
					if rebuildTrayFn != nil {
						rebuildTrayFn()
					}
				},
				OnReload: func() {
					go func() {
						_, _ = reloadFn(appCtx, nil)
					}()
				},
				OnOpenLogsDir: func() {
					_ = os.MkdirAll(logDir, 0o700)
					go func() { _ = openDirInExplorer(logDir) }()
				},
				OnOpenSettings: func() {
					if settingsWin != nil {
						settingsWin.Show()
						settingsWin.Focus()
						syncMeterPreviewFn()
					}
				},
				OnQuit: func() {
					appQuitting.Store(true)
					appLog.RecordQuitIntent("tray_quit")
					stopMeter()
					mygo.App.Quit()
				},
			}
		}

		rebuildTrayFn = func() {
			if tray == nil {
				return
			}
			cfgMu.Lock()
			curCfg := cfg
			micsSnap := append([]audio.DeviceInfo(nil), trayMics...)
			infosSnap := append([]vktypes.ChannelInfo(nil), chanInfos...)
			cfgMu.Unlock()
			p := pausedAtomic.Load()
			hookOK := backend.IsAccessibilityGranted()
			menu := vkui.BuildTrayMenu(trayStatusHeading(curCfg, p, hookOK), infosSnap, curCfg.Channel, micsSnap, curCfg.Mic, p, makeTrayCallbacks())
			tray.SetMenu(menu)
		}

		initHookOK := backend.IsAccessibilityGranted()
		tray, _ = vkui.NewAppTray(
			assets.TrayIconPNG,
			trayStatusHeading(cfg, false, initHookOK),
			chanInfos,
			cfg.Channel,
			trayMics,
			cfg.Mic,
			false,
			makeTrayCallbacks(),
		)

		// Drain hotkey events asynchronously off the OS keyboard hook thread!
		go func() {
			for {
				select {
				case <-appCtx.Done():
					return
				case ev := <-hotEventCh:
					switch ev.Kind {
					case platform.HotRecorded:
						if ev.Recorded != nil {
							applyAndSaveSettings(func(s *settings.Settings) {
								s.TapShortcut = &settings.Shortcut{
									Code: ev.Recorded.Code,
									Mods: ev.Recorded.Mods,
									Name: ev.Recorded.Name,
								}
							})
						}
						if settingsWin != nil {
							settingsWin.Update(func() {
								settingsState.RecordingHotkey.Set("")
								if ev.Recorded != nil {
									settingsState.TapKeyName.Set(ev.Recorded.Name)
								}
							})
						}
						continue
					case platform.HotRecordedHold:
						if ev.RecordedHold != nil {
							applyAndSaveSettings(func(s *settings.Settings) {
								s.HoldKey = settings.CustomHold
								s.HoldCombo = &settings.Combo{
									Codes: append([]uint32(nil), ev.RecordedHold.Codes...),
									Name:  ev.RecordedHold.Name,
								}
							})
						}
						if settingsWin != nil {
							settingsWin.Update(func() {
								settingsState.RecordingHotkey.Set("")
								if ev.RecordedHold != nil {
									settingsState.HoldKeyID.Set(settings.CustomHold)
									settingsState.HoldKeyName.Set(ev.RecordedHold.Name)
								}
							})
						}
						continue
					}
					if pausedAtomic.Load() {
						continue
					}
					if ev.Kind == platform.HotPress || ev.Kind == platform.HotLongPress || ev.Kind == platform.HotTap {
						stopMeter()
					}
					// Strict FIFO ordering prevents HotRelease/HotEscape from overtaking
					// HotLongPress/HotTap while AsyncProviderIO keeps dial & Finish non-blocking.
					_ = ctl.HandleHotEvent(appCtx, ev)
				}
			}
		}()

		type replayReq struct {
			code uint32
			down bool
		}
		replayCh := make(chan replayReq, 64)
		go func() {
			for {
				select {
				case <-appCtx.Done():
					return
				case req := <-replayCh:
					_ = backend.InjectKey(req.code, req.down)
				}
			}
		}()

		hm = platform.NewHotkeyMachine(runtime.GOOS == "windows", func(code uint32, down bool) {
			select {
			case replayCh <- replayReq{code: code, down: down}:
			default:
				replayDropped.Add(1)
			}
		}, func(ev platform.HotEvent) {
			select {
			case hotEventCh <- ev:
			default:
				hotEventDropped.Add(1)
			}
		})
		hm.SetConfig(buildHotkeyConfigFromSettings(cfg))
		hm.SetOnNavigate(ctl.NotifyUserNavigation)
		syncHotkeyPicking()

		go func() {
			if err := backend.StartHotkeyListener(appCtx, hm.Handle); err != nil {
				appLog.Error("hotkey_listener_error", slog.String("error_code", applog.ClassifyError(err)))
			}
		}()
		go func() {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if platform.IsHotkeyHookActive() {
					appLog.Info("hotkey_listener_ready", slog.Bool("hook_installed", true))
					return
				}
				select {
				case <-appCtx.Done():
					return
				case <-time.After(150 * time.Millisecond):
				}
			}
			appLog.Warn("hotkey_listener_ready",
				slog.Bool("hook_installed", platform.IsHotkeyHookActive()),
				slog.Bool("accessibility", backend.IsAccessibilityGranted()),
			)
		}()

		if dl := extractDeepLinkArg(args); dl != "" {
			if spec, err := ipc.ParseDeepLink(dl); err == nil {
				enqueueDeepLink(spec)
			}
		}
	})

	return mygo.App.Run()
}

func resolveProviderAuth(accStore *settings.AccountsStore, id string) string {
	switch id {
	case "qwenapp":
		return accStore.Get(settings.QwenAppLogin)
	case "bageshuo":
		return accStore.Get(settings.BageshuoLogin)
	case "chatterfly":
		return accStore.GetChatterflyToken()
	default:
		return ""
	}
}
