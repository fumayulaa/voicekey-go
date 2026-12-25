package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/fumayulaa/voicekey-go/assets"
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
	vkui "github.com/fumayulaa/voicekey-go/internal/ui"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
	"github.com/fumayulaa/voicekey-go/internal/wasmhost"
)

const AppVersion = "1.0.4"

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
	fmt.Printf("  Opus Self-Test   : %s (Baidu 32kbps CBR = %dB, final_range_ok=%v)\n", rep.OpusSelfTest, rep.OpusBaiduCBRBytes, rep.OpusFinalRangeNonZero)
	fmt.Printf("  Accessibility    : %v\n", rep.AccessibilityGranted)
	return nil
}

func runTestBuiltin(args []string) error {
	fs := flag.NewFlagSet("test-builtin", flag.ContinueOnError)
	fast := fs.Bool("fast", false, "Stream frames without 20ms real-time sleep")
	asJSON := fs.Bool("json", false, "Emit JSON result")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return errors.New("usage: voicekey test-builtin [--fast] [--json] <provider-id> <sample.wav>")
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
	var opusEnc *opus.Encoder
	if spec.Codec == vktypes.CodecOpus {
		app := opus.AppAudio
		if spec.OpusApp == vktypes.OpusAppVoIP {
			app = opus.AppVoIP
		}
		opusEnc, err = opus.NewEncoder(ctx, opus.Config{
			SampleRate: 16000,
			Channels:   1,
			App:        app,
			Bitrate:    spec.Bitrate,
			Complexity: spec.Complexity,
			VBR:        spec.VBR,
		})
		if err != nil {
			return err
		}
		defer opusEnc.Close(ctx)
	}

	start := time.Now()
	doneCh := make(chan vktypes.TranscriptEvent, 1)
	var finalOnce sync.Once
	sess, err := target.StartSession(ctx, "cli-test", func(ev vktypes.TranscriptEvent) {
		switch ev.Type {
		case vktypes.EventPartial:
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
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"provider_id": providerID,
				"type":        ev.Type,
				"text":        ev.Text,
				"error":       ev.Message,
				"elapsed_ms":  elapsedMS,
			})
		}
		if ev.Type == vktypes.EventFinal {
			fmt.Printf("FINAL: %s (%.2fs)\n", ev.Text, float64(elapsedMS)/1000.0)
			return nil
		}
		return fmt.Errorf("%s: %s", ev.Type, ev.Message)
	case <-ctx.Done():
		_ = sess.Cancel()
		return ctx.Err()
	}
}

type opusPool struct {
	mu   sync.Mutex
	encs map[string]*opus.Encoder
}

func newOpusPool() *opusPool {
	return &opusPool{encs: make(map[string]*opus.Encoder)}
}

func (p *opusPool) Encode(ctx context.Context, spec vktypes.AudioSpec, pcm []int16) ([]byte, uint32, error) {
	key := fmt.Sprintf("%s:%d:%d:%v", spec.OpusApp, spec.Bitrate, spec.Complexity, spec.VBR)
	p.mu.Lock()
	enc, ok := p.encs[key]
	if !ok {
		app := opus.AppAudio
		if spec.OpusApp == vktypes.OpusAppVoIP {
			app = opus.AppVoIP
		}
		var err error
		enc, err = opus.NewEncoder(ctx, opus.Config{
			SampleRate: 16000,
			Channels:   1,
			App:        app,
			Bitrate:    spec.Bitrate,
			Complexity: spec.Complexity,
			VBR:        spec.VBR,
		})
		if err != nil {
			p.mu.Unlock()
			return nil, 0, err
		}
		p.encs[key] = enc
	}
	p.mu.Unlock()
	return enc.Encode(ctx, pcm)
}

func (p *opusPool) Close(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, enc := range p.encs {
		_ = enc.Close(ctx)
	}
	p.encs = make(map[string]*opus.Encoder)
}

func extractDeepLinkArg(args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "voicekey://") {
			return a
		}
	}
	return ""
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

func runDesktopApp(args []string) error {
	dataDir := settings.DataDir()
	mygo.App.SetName("VoiceKey")
	mygo.App.SetVersion(AppVersion)

	if !mygo.App.RequestSingleInstanceLock() {
		if dl := extractDeepLinkArg(args); dl != "" {
			if spec, err := ipc.ParseDeepLink(dl); err == nil {
				_ = ipc.NewClient(dataDir).Call(context.Background(), ipc.MethodPluginInstallDeeplink, spec, nil)
			}
		}
		return nil
	}

	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	cfg, _ := settings.LoadSettings(dataDir)
	accStore := settings.NewAccountsStore(dataDir)
	pluginStore := pluginmgr.NewStore(dataDir)

	wasmRT, err := wasmhost.NewRuntime(wasmhost.Options{DataDir: dataDir})
	if err != nil {
		return fmt.Errorf("init wasm runtime: %w", err)
	}
	defer wasmRT.Close(context.Background())

	opPool := newOpusPool()
	defer opPool.Close(context.Background())

	registry := pluginrt.NewRegistry()
	defer registry.Close()

	loadAllProviders := func() ([]vktypes.Provider, []vktypes.ChannelInfo, []vktypes.PluginManifest) {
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

		members := make([]pluginrt.GroupMember, 0, len(cfg.Multi))
		for _, mid := range cfg.Multi {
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
		for _, rg := range cfg.RoutingGroups {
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

	provs, chanInfos, wasmManifests := loadAllProviders()

	hudState := vkui.NewHudState()
	pickState := vkui.NewPickState()
	settingsState := vkui.NewSettingsState()
	settingsState.Plugins.Set(wasmManifests)
	settingsState.ActiveEngine.Set(cfg.Channel)
	settingsState.StreamTyping.Set(cfg.Streaming)
	settingsState.PostSpeechSeconds.Set(cfg.Silence)
	settingsState.SoundEnabled.Set(cfg.SoundEnabled)
	settingsState.VolumeDucking.Set(cfg.LowerSystemVolume)
	settingsState.VolumeReduction.Set(float64(cfg.LowerSystemVolumePercent))
	settingsState.OpenAtLogin.Set(cfg.Autostart)
	settingsState.Theme.Set(cfg.Theme)
	if cfg.HoldCombo != nil && cfg.HoldCombo.Name != "" {
		settingsState.HoldKeyName.Set(cfg.HoldCombo.Name)
	}
	if cfg.TapShortcut != nil && cfg.TapShortcut.Name != "" {
		settingsState.TapKeyName.Set(cfg.TapShortcut.Name)
	}
	if cfg.Onboarded {
		settingsState.ActivePage.Set(vkui.PageRecognize)
	}

	backend := platform.DefaultBackend()
	capture := audio.NewMyGoCapture(cfg.Mic)
	soundPlayer := audio.NewSoundCuePlayer(cfg.SoundEnabled)

	var hudWin, pickWin, settingsWin *mygo.Window
	var hm *platform.HotkeyMachine
	var stateMu sync.Mutex
	var pickActive, hudPending bool
	syncHotkeyPicking := func() {
		stateMu.Lock()
		picking := pickActive || hudPending
		stateMu.Unlock()
		if hm != nil {
			hm.SetPicking(picking)
		}
	}

	ctl := controller.NewController(controller.Config{
		Backend:    backend,
		Capture:    capture,
		OpusEncode: opPool.Encode,
		Providers:  provs,
		JevPick: func(ctx context.Context, rows []controller.CandidateRow) (int, error) {
			if cfg.Jev.Mode == jev.ModeOff {
				return 0, errors.New("jev disabled")
			}
			texts := make([]string, len(rows))
			for i, r := range rows {
				texts[i] = r.Text
			}
			picked, err := jev.Pick(ctx, cfg.Jev, texts)
			if err != nil {
				return 0, err
			}
			return picked.Index, nil
		},
		Settings: controller.Settings{
			ActiveProviderID:  cfg.Channel,
			MultiProviderIDs:  cfg.Multi,
			PickMode:          cfg.Channel == "all",
			StreamTyping:      cfg.Streaming,
			PostSpeechSilence: time.Duration(cfg.Silence * float64(time.Second)),
			VolumeDuckEnabled: cfg.LowerSystemVolume,
			VolumeFraction:    cfg.RetainedSystemVolumeFraction(),
			JevEnabled:        cfg.Jev.Mode != jev.ModeOff,
			PickGrace:         time.Duration(cfg.Jev.SelectionWaitMS) * time.Millisecond,
		},
		Callbacks: controller.Callbacks{
			OnHud: func(snap controller.HudSnapshot) {
				stateMu.Lock()
				hudPending = snap.PendingConfirm
				stateMu.Unlock()
				syncHotkeyPicking()
				if hudWin == nil {
					return
				}
				hudWin.Update(func() {
					hudState.Apply(snap)
					hudWin.SetIgnoreMouseEvents(!snap.PendingConfirm)
					if snap.Mode != controller.ModeIdle || snap.PendingConfirm || snap.Err != "" {
						hudWin.ShowInactive()
					} else {
						hudWin.Hide()
					}
				})
			},
			OnPick: func(snap controller.PickSnapshot) {
				showPick := len(snap.Rows) > 1 && ctlModeIsPick(snap)
				stateMu.Lock()
				pickActive = showPick
				stateMu.Unlock()
				syncHotkeyPicking()
				if pickWin == nil {
					return
				}
				pickWin.Update(func() {
					pickState.Apply(snap)
					if showPick {
						x, y := pickWin.Position()
						vkui.ResizePickWindow(pickWin, x, y, len(snap.Rows))
						pickWin.ShowInactive()
					} else {
						pickWin.Hide()
					}
				})
			},
			OnCompare: func(rows []controller.CandidateRow) {
				if settingsWin == nil {
					return
				}
				settingsWin.Update(func() {
					settingsState.CompareRows.Set(rows)
				})
			},
			OnChime: func(ev audio.SoundEvent) {
				soundPlayer.Play(ev)
			},
		},
	})
	defer ctl.Shutdown()

	hudState.OnConfirmPending = func() {
		go func() {
			_ = ctl.ConfirmPendingCommit(appCtx)
		}()
	}
	hudState.OnDismissPending = func() {
		ctl.DismissPendingCommit()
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

	ipcSrv := ipc.NewServer(dataDir)
	ipcSrv.Register(ipc.MethodSessionToggle, func(ctx context.Context, _ json.RawMessage) (any, error) {
		if ctl.IsRecording() {
			err := ctl.StopRecording(ctx)
			return map[string]any{"recording": false}, err
		}
		err := ctl.StartSession(appCtx, true)
		return map[string]any{"recording": err == nil}, err
	})
	ipcSrv.Register(ipc.MethodSessionStart, func(_ context.Context, _ json.RawMessage) (any, error) {
		err := ctl.StartSession(appCtx, true)
		return map[string]any{"recording": err == nil}, err
	})
	ipcSrv.Register(ipc.MethodSessionStop, func(ctx context.Context, _ json.RawMessage) (any, error) {
		err := ctl.StopRecording(ctx)
		return map[string]any{"recording": false}, err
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
	ipcSrv.Register(ipc.MethodSessionStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		pt := ctl.PendingTranscript()
		return map[string]any{
			"version":         AppVersion,
			"mode":            ctl.Mode().String(),
			"recording":       ctl.IsRecording(),
			"channel":         cfg.Channel,
			"pending_confirm": pt != "",
			"pending_text":    pt,
		}, nil
	})
	reloadFn := func(_ context.Context, _ json.RawMessage) (any, error) {
		if latestCfg, lerr := settings.LoadSettings(dataDir); lerr == nil {
			cfg = latestCfg
			if hm != nil {
				hm.SetConfig(buildHotkeyConfigFromSettings(cfg))
			}
		}
		pList, _, wList := loadAllProviders()
		ctl.SetProviders(pList)
		if settingsWin != nil {
			settingsWin.Update(func() {
				settingsState.Plugins.Set(wList)
			})
		}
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
	_ = ipcSrv.Start(appCtx)
	defer ipcSrv.Close()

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
		_ = mygo.App.RegisterURLScheme("voicekey")

		hudOpts := vkui.HudWindowOptions()
		hudOpts.Hidden = true
		hudOpts.Content = ui.View(vkui.HudView(hudState))
		hudWin = mygo.NewWindow(hudOpts)

		pickOpts := vkui.PickWindowOptions(3)
		pickOpts.Hidden = true
		pickOpts.Content = ui.View(vkui.PickView(pickState, func(idx int) {
			_ = ctl.ChooseCandidate(appCtx, idx)
		}, func() {
			ctl.CancelSession()
		}))
		pickWin = mygo.NewWindow(pickOpts)

		settingsState.OnOpenAtLoginChanged = func(open bool) {
			_ = mygo.App.SetOpenAtLogin(open)
			cfg.Autostart = open
			_ = settings.SaveSettings(dataDir, cfg)
		}
		settingsState.OnThemeChanged = func(th string) {
			cfg.Theme = th
			_ = settings.SaveSettings(dataDir, cfg)
		}
		settingsState.OnStartCompare = func() {
			settingsState.Comparing.Set(true)
			_ = ctl.StartCompare(appCtx, nil)
		}
		settingsState.OnStopCompare = func() {
			settingsState.Comparing.Set(false)
			_ = ctl.StopRecording(appCtx)
		}
		settingsState.OnSaveCookie = func(accountID, cookie string) {
			_ = accStore.Set(accountID, cookie)
			pList, _, _ := loadAllProviders()
			ctl.SetProviders(pList)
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
					pList, _, _ := loadAllProviders()
					ctl.SetProviders(pList)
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
		setOpts.Hidden = cfg.Onboarded
		setOpts.Content = ui.View(vkui.SettingsView(settingsState))
		settingsWin = mygo.NewWindow(setOpts)
		settingsWin.OnClose(func(e *mygo.CloseEvent) {
			e.PreventDefault()
			settingsWin.Hide()
		})

		var tray *mygo.Tray
		var paused bool
		rebuildTray := func() {
			if tray == nil {
				return
			}
			menu := vkui.BuildTrayMenu("VoiceKey 就绪", chanInfos, cfg.Channel, paused, vkui.TrayCallbacks{
				OnSelectChannel: func(id string) {
					cfg.Channel = id
					_ = settings.SaveSettings(dataDir, cfg)
					ctl.UpdateSettings(controller.Settings{
						ActiveProviderID:  cfg.Channel,
						MultiProviderIDs:  cfg.Multi,
						PickMode:          cfg.Channel == "all",
						StreamTyping:      cfg.Streaming,
						PostSpeechSilence: time.Duration(cfg.Silence * float64(time.Second)),
						VolumeDuckEnabled: cfg.LowerSystemVolume,
						VolumeFraction:    cfg.RetainedSystemVolumeFraction(),
						JevEnabled:        cfg.Jev.Mode != jev.ModeOff,
						PickGrace:         time.Duration(cfg.Jev.SelectionWaitMS) * time.Millisecond,
					})
				},
				OnTogglePause: func(p bool) {
					paused = p
					if hm != nil {
						hm.SetPaused(p)
					}
				},
				OnOpenSettings: func() {
					settingsWin.Show()
					settingsWin.Focus()
				},
				OnQuit: func() {
					mygo.App.Quit()
				},
			})
			tray.SetMenu(menu)
		}

		tray, _ = vkui.NewAppTray(assets.TrayIconPNG, "VoiceKey 就绪", chanInfos, cfg.Channel, paused, vkui.TrayCallbacks{
			OnSelectChannel: func(id string) {
				cfg.Channel = id
				_ = settings.SaveSettings(dataDir, cfg)
				rebuildTray()
			},
			OnTogglePause: func(p bool) {
				paused = p
				if hm != nil {
					hm.SetPaused(p)
				}
				rebuildTray()
			},
			OnOpenSettings: func() {
				settingsWin.Show()
				settingsWin.Focus()
			},
			OnQuit: func() {
				mygo.App.Quit()
			},
		})

		hm = platform.NewHotkeyMachine(runtime.GOOS == "windows", func(code uint32, down bool) {
			_ = backend.InjectKey(code, down)
		}, func(ev platform.HotEvent) {
			switch ev.Kind {
			case platform.HotRecorded:
				if ev.Recorded != nil {
					cfg.TapShortcut = &settings.Shortcut{
						Code: ev.Recorded.Code,
						Mods: ev.Recorded.Mods,
						Name: ev.Recorded.Name,
					}
					_ = settings.SaveSettings(dataDir, cfg)
					hm.SetConfig(buildHotkeyConfigFromSettings(cfg))
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.TapKeyName.Set(ev.Recorded.Name)
						})
					}
				}
				return
			case platform.HotRecordedHold:
				if ev.RecordedHold != nil {
					cfg.HoldKey = settings.CustomHold
					cfg.HoldCombo = &settings.Combo{
						Codes: append([]uint32(nil), ev.RecordedHold.Codes...),
						Name:  ev.RecordedHold.Name,
					}
					_ = settings.SaveSettings(dataDir, cfg)
					hm.SetConfig(buildHotkeyConfigFromSettings(cfg))
					if settingsWin != nil {
						settingsWin.Update(func() {
							settingsState.HoldKeyName.Set(ev.RecordedHold.Name)
						})
					}
				}
				return
			}
			if paused {
				return
			}
			_ = ctl.HandleHotEvent(appCtx, ev)
		})
		hm.SetConfig(buildHotkeyConfigFromSettings(cfg))
		syncHotkeyPicking()

		go func() {
			_ = backend.StartHotkeyListener(appCtx, hm.Handle)
		}()

		if dl := extractDeepLinkArg(args); dl != "" {
			if spec, err := ipc.ParseDeepLink(dl); err == nil {
				enqueueDeepLink(spec)
			}
		}
	})

	return mygo.App.Run()
}

func ctlModeIsPick(snap controller.PickSnapshot) bool {
	if snap.Recording {
		return true
	}
	for _, r := range snap.Rows {
		if r.State == controller.RowWait || r.State == controller.RowFinal {
			return true
		}
	}
	return false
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
