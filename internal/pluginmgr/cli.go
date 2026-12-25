package pluginmgr

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/ipc"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
	"github.com/fumayulaa/voicekey-go/internal/wasmhost"
)

// CLIOptions configures RunPluginCLI.
type CLIOptions struct {
	DataDir               string
	Stdout                io.Writer
	Stderr                io.Writer
	Marketplace           *MarketplaceClient
	AllowLocalhostForTest bool
}

// TestReport is emitted by `voicekey plugin test <id> <sample.wav> [--cold] [--json]`.
type TestReport struct {
	PluginID      string `json:"plugin_id"`
	CompileMS     int64  `json:"compile_ms"`
	InstantiateMS int64  `json:"instantiate_ms"`
	ASRLatencyMS  int64  `json:"asr_latency_ms"`
	HTTPCalls     int64  `json:"http_calls"`
	Transcript    string `json:"transcript"`
	FramesSent    int    `json:"frames_sent"`
}

// RunPluginCLI executes `voicekey plugin <subcommand> ...`.
func RunPluginCLI(ctx context.Context, args []string, opts CLIOptions) error {
	if opts.DataDir == "" {
		return errors.New("pluginmgr: DataDir is required")
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if len(args) == 0 {
		return errors.New("usage: voicekey plugin <add|login|list|enable|disable|update|remove|test|init|dev|pack|search> ...")
	}

	store := NewStore(opts.DataDir)
	sub, rest := args[0], args[1:]

	switch sub {
	case "add":
		return cmdAdd(ctx, store, rest, opts)
	case "login":
		return cmdLogin(ctx, store, rest, opts)
	case "list":
		return cmdList(store, rest, opts.Stdout)
	case "enable":
		if len(rest) < 1 {
			return errors.New("usage: voicekey plugin enable <id>")
		}
		if err := store.SetEnabled(rest[0], true); err != nil {
			return err
		}
		fmt.Fprintf(opts.Stdout, "enabled %s\n", rest[0])
		return nil
	case "disable":
		if len(rest) < 1 {
			return errors.New("usage: voicekey plugin disable <id>")
		}
		if err := store.SetEnabled(rest[0], false); err != nil {
			return err
		}
		fmt.Fprintf(opts.Stdout, "disabled %s\n", rest[0])
		return nil
	case "update":
		return cmdUpdate(store, rest, opts.Stdout)
	case "remove":
		if len(rest) < 1 {
			return errors.New("usage: voicekey plugin remove <id>")
		}
		if err := store.Remove(rest[0]); err != nil {
			return err
		}
		fmt.Fprintf(opts.Stdout, "removed %s\n", rest[0])
		return nil
	case "test":
		return cmdTest(ctx, store, rest, opts)
	case "init":
		return cmdInit(rest, opts.Stdout)
	case "dev":
		return cmdDev(ctx, rest, opts)
	case "pack":
		return cmdPack(rest, opts.Stdout)
	case "search":
		return cmdSearch(ctx, rest, opts)
	default:
		return fmt.Errorf("unknown plugin subcommand: %s", sub)
	}
}

// reorderFlags moves flag arguments (--flag / --flag=val / --flag val) before positional args
// so Go's stdlib flag.FlagSet accepts flags in any position.
func reorderFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && !boolFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func cmdAdd(ctx context.Context, store *Store, args []string, opts CLIOptions) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sha := fs.String("sha256", "", "expected SHA-256 hex digest of plugin.wasm")
	ref := fs.String("ref", "latest", "source ref or version")
	_ = fs.Bool("yes", false, "confirm plugin network/memory permissions non-interactively")
	_ = fs.Bool("pin", false, "pin installed plugin version")
	forceGitHub := fs.Bool("github", false, "strictly acquire from GitHub Release (ignore any local directory with matching owner/repo name)")
	forceOrigin := fs.Bool("force-replace-origin", false, "replace existing plugin from a different publisher and wipe old credentials")
	if err := fs.Parse(reorderFlags(args, map[string]bool{
		"yes":                  true,
		"pin":                  true,
		"github":               true,
		"force-replace-origin": true,
	})); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: voicekey plugin add <owner/repo|dir> [--github] [--ref <tag>] [--sha256 <hex>] [--yes] [--pin] [--force-replace-origin]")
	}
	rawSource := fs.Arg(0)
	var explicitOrigin PluginOrigin
	dir := rawSource
	if !*forceGitHub {
		if st, err := os.Stat(rawSource); err == nil && st.IsDir() {
			orig, oerr := NewLocalDirOrigin(rawSource)
			if oerr != nil {
				return oerr
			}
			explicitOrigin = orig
			dir = filepath.FromSlash(orig.Locator)
		}
	}
	if explicitOrigin.IsZero() {
		if !strings.HasPrefix(rawSource, ".") && !filepath.IsAbs(rawSource) && strings.Count(rawSource, "/") == 1 {
			orig, oerr := NewGitHubOrigin(rawSource)
			if oerr != nil {
				return oerr
			}
			mc := opts.Marketplace
			if mc == nil {
				mc = NewMarketplaceClient()
			}
			tmpDir, dlErr := mc.DownloadReleaseAssets(ctx, orig.Locator, *ref)
			if dlErr != nil {
				return dlErr
			}
			defer os.RemoveAll(tmpDir)
			dir = tmpDir
			explicitOrigin = orig
		} else {
			return fmt.Errorf("plugin source directory %q does not exist", rawSource)
		}
	}
	manB, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("read manifest.json: %w", err)
	}
	var man vktypes.PluginManifest
	if err := json.Unmarshal(manB, &man); err != nil {
		return fmt.Errorf("parse manifest.json: %w", err)
	}
	if err := ValidatePluginID(man.ID); err != nil {
		return err
	}
	wasmB, err := os.ReadFile(filepath.Join(dir, "plugin.wasm"))
	if err != nil {
		return fmt.Errorf("read plugin.wasm: %w", err)
	}
	expected := *sha
	if expected == "" {
		expected = man.SHA256
	}
	rec, err := store.InstallOrUpdateWithOptions(man, wasmB, explicitOrigin.String(), *ref, expected, InstallOptions{
		ExplicitOrigin:     explicitOrigin,
		AllowPermExpand:    true,
		AllowOriginReplace: *forceOrigin,
	})
	if err != nil {
		return err
	}
	// Best-effort hot notify running VoiceKey desktop instance via local IPC
	_ = ipc.NewClient(store.DataDir).Call(ctx, ipc.MethodPluginReload, nil, nil)
	fmt.Fprintf(opts.Stdout, "installed %s@%s (%s)\n", rec.ID, rec.Manifest.Version, rec.SHA256)
	return nil
}

func cmdUpdate(store *Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sha := fs.String("sha256", "", "expected SHA-256 hex digest")
	allowExpand := fs.Bool("allow-permission-expand", false, "allow expanded allowed_hosts/auth permissions")
	forceOrigin := fs.Bool("force-replace-origin", false, "allow replacing plugin from a different origin")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"allow-permission-expand": true, "force-replace-origin": true})); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: voicekey plugin update <dir> [--sha256 <hex>] [--allow-permission-expand] [--force-replace-origin]")
	}
	dir := fs.Arg(0)
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("update requires an existing local plugin directory: %q", dir)
	}
	explicitOrigin, err := NewLocalDirOrigin(dir)
	if err != nil {
		return err
	}
	dir = filepath.FromSlash(explicitOrigin.Locator)
	manB, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	var man vktypes.PluginManifest
	if err := json.Unmarshal(manB, &man); err != nil {
		return err
	}
	if err := ValidatePluginID(man.ID); err != nil {
		return err
	}
	wasmB, err := os.ReadFile(filepath.Join(dir, "plugin.wasm"))
	if err != nil {
		return err
	}
	expected := *sha
	if expected == "" {
		expected = man.SHA256
	}
	rec, err := store.InstallOrUpdateWithOptions(man, wasmB, explicitOrigin.String(), "update", expected, InstallOptions{
		ExplicitOrigin:     explicitOrigin,
		AllowPermExpand:    *allowExpand,
		AllowOriginReplace: *forceOrigin,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "updated %s@%s (%s)\n", rec.ID, rec.Manifest.Version, rec.SHA256)
	return nil
}

func cmdLogin(ctx context.Context, store *Store, args []string, opts CLIOptions) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	token := fs.String("token", "", "auth token or cookie string")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: voicekey plugin login <id> --token <value>")
	}
	id := fs.Arg(0)
	if *token == "" {
		return errors.New("login requires --token <value>")
	}
	wasmB, man, err := store.ReadVerifiedWASM(id)
	if err != nil {
		return err
	}
	rt, err := wasmhost.NewRuntime(wasmhost.Options{
		DataDir:               opts.DataDir,
		AllowLocalhostForTest: opts.AllowLocalhostForTest,
	})
	if err != nil {
		return err
	}
	defer rt.Close(ctx)
	prov, err := rt.LoadPlugin(ctx, wasmB, man)
	if err != nil {
		return err
	}
	defer prov.Close()
	if err := prov.VerifyAuth(ctx, *token); err != nil {
		return err
	}
	if err := store.SetAuth(id, *token); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "logged in %s\n", id)
	return nil
}

func cmdList(store *Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rf, err := store.Load()
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(rf.Plugins))
	for id := range rf.Plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if *asJSON {
		list := make([]PluginRecord, 0, len(ids))
		for _, id := range ids {
			list = append(list, rf.Plugins[id])
		}
		return json.NewEncoder(out).Encode(list)
	}
	for _, id := range ids {
		rec := rf.Plugins[id]
		state := "disabled"
		if rec.Enabled {
			state = "enabled"
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", rec.ID, rec.Manifest.Version, state, rec.SHA256[:min(12, len(rec.SHA256))])
	}
	return nil
}

func cmdTest(ctx context.Context, store *Store, args []string, opts CLIOptions) error {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cold := fs.Bool("cold", false, "use a fresh empty WASM compilation cache")
	asJSON := fs.Bool("json", false, "output JSON report")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"cold": true, "json": true})); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return errors.New("usage: voicekey plugin test <id> <sample.wav> [--cold] [--json]")
	}
	id := fs.Arg(0)
	wavPath := fs.Arg(1)

	rf, err := store.Load()
	if err != nil {
		return err
	}
	rec, ok := rf.Plugins[id]
	if !ok {
		return fmt.Errorf("plugin %q not found", id)
	}
	wasmB, man, err := store.ReadVerifiedWASM(id)
	if err != nil {
		return err
	}
	samples, sampleRate, err := ReadWAVPCM16(wavPath)
	if err != nil {
		return err
	}

	cacheDir := filepath.Join(opts.DataDir, "wasm-cache")
	if *cold {
		tmpCache, err := os.MkdirTemp("", "voicekey-cold-cache-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpCache)
		cacheDir = tmpCache
	}

	rt, err := wasmhost.NewRuntime(wasmhost.Options{
		DataDir:               opts.DataDir,
		CacheDir:              cacheDir,
		AllowLocalhostForTest: opts.AllowLocalhostForTest,
	})
	if err != nil {
		return err
	}
	defer rt.Close(ctx)

	prov, err := rt.LoadPlugin(ctx, wasmB, man)
	if err != nil {
		return err
	}
	defer prov.Close()

	if err := prov.Init(rec.Config, rec.Auth); err != nil {
		return err
	}

	var finals []string
	var partials []string
	tStart := time.Now()
	sess, err := prov.StartSession(ctx, "cli-test", func(ev vktypes.TranscriptEvent) {
		switch ev.Type {
		case vktypes.EventFinal:
			finals = append(finals, ev.Text)
		case vktypes.EventPartial:
			partials = append(partials, ev.Text)
		}
	})
	if err != nil {
		return err
	}

	frameMS := man.Audio.FrameMS
	if frameMS <= 0 {
		frameMS = 20
	}
	frameLen := sampleRate * frameMS / 1000
	if frameLen <= 0 {
		frameLen = 320
	}
	var seq uint32
	for off := 0; off < len(samples); off += frameLen {
		end := off + frameLen
		isLast := false
		if end >= len(samples) {
			end = len(samples)
			isLast = true
		}
		seq++
		if err := sess.PushFrame(ctx, vktypes.EncodedFrame{
			Seq:    seq,
			PCM16:  samples[off:end],
			IsLast: isLast,
		}); err != nil {
			_ = sess.Cancel()
			return err
		}
	}
	if err := sess.Finish(ctx); err != nil {
		return err
	}
	asrLatency := time.Since(tStart).Milliseconds()
	m := prov.Metrics()
	transcript := strings.Join(finals, " ")
	if transcript == "" {
		transcript = strings.Join(partials, " ")
	}
	rep := TestReport{
		PluginID:      id,
		CompileMS:     m.CompileMS,
		InstantiateMS: m.InstantiateMS,
		ASRLatencyMS:  asrLatency,
		HTTPCalls:     m.HTTPCalls,
		Transcript:    transcript,
		FramesSent:    int(seq),
	}
	if *asJSON {
		return json.NewEncoder(opts.Stdout).Encode(rep)
	}
	fmt.Fprintf(opts.Stdout, "plugin=%s compile_ms=%d instantiate_ms=%d asr_latency_ms=%d http_calls=%d frames=%d transcript=%q\n",
		rep.PluginID, rep.CompileMS, rep.InstantiateMS, rep.ASRLatencyMS, rep.HTTPCalls, rep.FramesSent, rep.Transcript)
	return nil
}

func cmdInit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	lang := fs.String("lang", "go", "template language (go|rust)")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: voicekey plugin init <name> [--lang go|rust]")
	}
	name := fs.Arg(0)
	baseID := filepath.Base(name)
	if err := ValidatePluginID(baseID); err != nil {
		return err
	}
	if err := os.MkdirAll(name, 0o755); err != nil {
		return err
	}
	man := vktypes.PluginManifest{
		ID:      baseID,
		Name:    baseID,
		Version: "0.1.0",
		API:     "v1",
		Kind:    "asr",
		Audio:   vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
		Auth:    vktypes.AuthSpec{Type: "api_key"},
		Net:     vktypes.NetSpec{AllowedHosts: []string{"api.example.com"}},
	}
	mb, _ := json.MarshalIndent(man, "", "  ")
	if err := os.WriteFile(filepath.Join(name, "manifest.json"), mb, 0o644); err != nil {
		return err
	}
	switch strings.ToLower(*lang) {
	case "go":
		src := `package main

import "github.com/fumayulaa/voicekey-go/pkg/wasmguest"

type plugin struct{}

func (p *plugin) ManifestJSON() string { return "{}" }
func (p *plugin) Init(cfgJSON, auth string) int32 { return 0 }
func (p *plugin) Prewarm() int32 { return 0 }
func (p *plugin) VerifyAuth(auth string) int32 { return 0 }
func (p *plugin) SessionStart() int32 { return 0 }
func (p *plugin) AudioFrame(data []byte, flags, finalRange uint32) int32 { return 0 }
func (p *plugin) SessionFinish() int32 { wasmguest.EmitFinal("ok"); return 0 }
func (p *plugin) SessionCancel() int32 { return 0 }

func init() { wasmguest.RegisterPlugin(&plugin{}) }
func main() {}
`
		if err := os.WriteFile(filepath.Join(name, "main.go"), []byte(src), 0o644); err != nil {
			return err
		}
	case "rust":
		src := `#[no_mangle]
pub extern "C" fn vk_init() -> i32 { 0 }
#[no_mangle]
pub extern "C" fn vk_session_start() -> i32 { 0 }
#[no_mangle]
pub extern "C" fn vk_session_finish() -> i32 { 0 }
#[no_mangle]
pub extern "C" fn vk_session_cancel() -> i32 { 0 }
`
		if err := os.WriteFile(filepath.Join(name, "lib.rs"), []byte(src), 0o644); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported --lang %q (expected go or rust)", *lang)
	}
	fmt.Fprintf(out, "initialized %s plugin template at %s\n", *lang, name)
	return nil
}

func cmdDev(ctx context.Context, args []string, opts CLIOptions) error {
	if len(args) < 1 {
		return errors.New("usage: voicekey plugin dev <dir>")
	}
	dir := args[0]
	buildAndReload := func() error {
		outWasm := filepath.Join(dir, "plugin.wasm")
		cmd := exec.CommandContext(ctx, "go", "build", "-buildmode=c-shared", "-o", outWasm, ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("wasip1 build failed: %w\n%s", err, string(b))
		}
		client := ipc.NewClient(opts.DataDir)
		return client.Call(ctx, ipc.MethodPluginHotReload, map[string]string{"dir": dir}, nil)
	}

	lastMod := latestModTime(dir)
	if err := buildAndReload(); err != nil {
		fmt.Fprintf(opts.Stderr, "dev initial reload error: %v\n", err)
	} else {
		fmt.Fprintf(opts.Stdout, "dev hot-reloaded %s\n", dir)
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			cur := latestModTime(dir)
			if cur.After(lastMod) {
				lastMod = cur
				if err := buildAndReload(); err != nil {
					fmt.Fprintf(opts.Stderr, "dev reload error: %v\n", err)
				} else {
					fmt.Fprintf(opts.Stdout, "dev hot-reloaded %s\n", dir)
				}
			}
		}
	}
}

func latestModTime(dir string) time.Time {
	var latest time.Time
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "manifest.json") {
			if info.ModTime().After(latest) {
				latest = info.ModTime()
			}
		}
		return nil
	})
	return latest
}

func cmdPack(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	outDir := fs.String("out", "dist", "output directory")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: voicekey plugin pack <dir> --out <dist>")
	}
	dir := fs.Arg(0)
	wasmB, err := os.ReadFile(filepath.Join(dir, "plugin.wasm"))
	if err != nil {
		return err
	}
	manB, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	var man vktypes.PluginManifest
	if err := json.Unmarshal(manB, &man); err != nil {
		return err
	}
	if err := ValidatePluginID(man.ID); err != nil {
		return err
	}
	digest := ComputeSHA256(wasmB)
	man.SHA256 = digest

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*outDir, "plugin.wasm"), wasmB, 0o644); err != nil {
		return err
	}
	mb, _ := json.MarshalIndent(man, "", "  ")
	if err := os.WriteFile(filepath.Join(*outDir, "manifest.json"), mb, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*outDir, "SHA256SUMS"), []byte(digest+"  plugin.wasm\n"), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(out, "packed %s to %s (sha256=%s)\n", man.ID, *outDir, digest)
	return nil
}

func cmdSearch(ctx context.Context, args []string, opts CLIOptions) error {
	query := strings.Join(args, " ")
	mc := opts.Marketplace
	if mc == nil {
		mc = NewMarketplaceClient()
	}
	items, err := mc.Search(ctx, query)
	if err != nil {
		return err
	}
	for _, it := range items {
		fmt.Fprintf(opts.Stdout, "%s\tstars=%d\t%s\n", it.FullName, it.StargazersCount, it.HTMLURL)
	}
	return nil
}
