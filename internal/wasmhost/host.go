package wasmhost

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

const (
	HostModuleName       = "voicekey_host"
	DefaultMemoryPages   = 1024 // 64 MiB
	SessionScratchBytes  = 4096
	FrameFlagIsLast      = uint32(1 << 0)
	FrameFlagIsRawBytes  = uint32(1 << 1)
	DefaultActorCallTime = 30 * time.Second
)

// Options configures a WASM host Runtime.
type Options struct {
	DataDir               string
	CacheDir              string
	AllowLocalhostForTest bool
	MemoryLimitPages      uint32
}

// Runtime hosts compiled and instantiated VoiceKey WASM plugins.
type Runtime struct {
	opts  Options
	cache wazero.CompilationCache
	mu    sync.Mutex
	// Each plugin gets its own wazero.Runtime instance with isolated host imports.
	// Sharing the CompilationCache keeps cold-start fast while preventing import collisions.
	closed bool
}

// NewRuntime initializes a WASM host runtime with disk compilation cache.
func NewRuntime(opts Options) (*Runtime, error) {
	if opts.DataDir == "" {
		return nil, errors.New("wasmhost: DataDir is required")
	}
	if opts.CacheDir == "" {
		opts.CacheDir = filepath.Join(opts.DataDir, "wasm-cache")
	}
	if opts.MemoryLimitPages == 0 {
		opts.MemoryLimitPages = DefaultMemoryPages
	}
	if err := os.MkdirAll(opts.CacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("create wasm cache dir: %w", err)
	}
	cache, err := wazero.NewCompilationCacheWithDir(opts.CacheDir)
	if err != nil {
		return nil, fmt.Errorf("open wasm compilation cache: %w", err)
	}
	return &Runtime{opts: opts, cache: cache}, nil
}

// Close releases the shared compilation cache.
func (r *Runtime) Close(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	if r.cache != nil {
		return r.cache.Close(ctx)
	}
	return nil
}

// LoadMetrics reports compile/instantiate timings and host call counts.
type LoadMetrics struct {
	CompileMS     int64 `json:"compile_ms"`
	InstantiateMS int64 `json:"instantiate_ms"`
	HTTPCalls     int64 `json:"http_calls"`
}

// HTTPRequestDTO matches the JSON contract for vk_http_request.
type HTTPRequestDTO struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	BodyB64   string            `json:"body_b64,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

// HTTPResponseDTO matches the JSON response contract for vk_http_request.
type HTTPResponseDTO struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	BodyB64 string            `json:"body_b64,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// WSConnectRequestDTO matches the JSON contract for vk_ws_connect.
type WSConnectRequestDTO struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

// WSConnectResponseDTO matches the JSON response contract for vk_ws_connect.
type WSConnectResponseDTO struct {
	ConnID int64  `json:"conn_id"`
	Error  string `json:"error,omitempty"`
}

type actorCmd struct {
	ctx  context.Context
	fn   func(ctx context.Context, mod api.Module) error
	done chan error
}

// PluginProvider implements vktypes.Provider backed by a single-actor WASM reactor module.
type PluginProvider struct {
	rt         wazero.Runtime
	mod        api.Module
	manifest   vktypes.PluginManifest
	pluginID   string
	dataDir    string
	policy     *SecurityPolicy
	kv         *KVStore
	ws         *wsManager
	logMu      sync.Mutex
	logFile    *os.File
	cfgJSON    []byte
	authStr    string
	stateMu    sync.RWMutex
	onEvent    func(vktypes.TranscriptEvent)
	sessionID  string
	sessionOn  atomic.Bool
	httpCalls  atomic.Int64
	metrics    LoadMetrics
	lifeCtx    context.Context
	lifeCancel context.CancelFunc
	cmdCh      chan actorCmd
	wsNotify   chan struct{}
	stopCh     chan struct{}
	stoppedCh  chan struct{}
	closeOnce  sync.Once
	fnAlloc    api.Function
	fnDealloc  api.Function
	fnManifest api.Function
	fnInit     api.Function
	fnPrewarm  api.Function
	fnVerify   api.Function
	fnStart    api.Function
	fnFrame    api.Function
	fnFinish   api.Function
	fnCancel   api.Function
	scratchPtr uint32
	scratchCap uint32
}

// IntersectAllowedHosts intersects guest-reported hosts against the host-approved manifest allowlist.
// The host-approved allowlist is always the strict upper bound: if hostAllowed is empty, outbound
// network access remains completely denied regardless of what the guest self-reports.
func IntersectAllowedHosts(hostAllowed, guestReported []string, allowLocalhost bool) []string {
	if len(hostAllowed) == 0 {
		return nil
	}
	if len(guestReported) == 0 {
		cp := make([]string, len(hostAllowed))
		copy(cp, hostAllowed)
		return cp
	}
	hostPol := NewSecurityPolicy(hostAllowed, allowLocalhost)
	var narrowed []string
	seen := make(map[string]bool, len(guestReported))
	for _, gh := range guestReported {
		g := strings.ToLower(strings.TrimSpace(gh))
		if g == "" || seen[g] {
			continue
		}
		if strings.HasPrefix(g, "*.") {
			// A guest wildcard is allowed only if the exact same or broader wildcard exists in hostAllowed.
			suffix := g[1:] // ".example.com"
			allowed := false
			for _, hh := range hostAllowed {
				h := strings.ToLower(strings.TrimSpace(hh))
				if h == g || (strings.HasPrefix(h, "*.") && strings.HasSuffix(suffix, h[1:])) {
					allowed = true
					break
				}
			}
			if allowed {
				seen[g] = true
				narrowed = append(narrowed, g)
			}
			continue
		}
		if hostPol.isHostAllowed(g) {
			seen[g] = true
			narrowed = append(narrowed, g)
		}
	}
	return narrowed
}

// LoadPlugin compiles, instantiates (reactor mode), and wraps a WASM plugin as a vktypes.Provider.
func (r *Runtime) LoadPlugin(ctx context.Context, wasmBytes []byte, expectedManifest vktypes.PluginManifest) (*PluginProvider, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("wasmhost: runtime is closed")
	}
	r.mu.Unlock()

	if len(wasmBytes) == 0 {
		return nil, errors.New("wasmhost: empty wasm module")
	}
	if expectedManifest.ID != "" {
		if err := ValidatePluginID(expectedManifest.ID); err != nil {
			return nil, err
		}
	}

	hostApprovedHosts := append([]string(nil), expectedManifest.Net.AllowedHosts...)

	cfg := wazero.NewRuntimeConfig().
		WithCompilationCache(r.cache).
		WithMemoryLimitPages(r.opts.MemoryLimitPages).
		WithCloseOnContextDone(true)
	wRT := wazero.NewRuntimeWithConfig(ctx, cfg)

	// Empty WASI FSConfig: zero host filesystem access.
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, wRT); err != nil {
		_ = wRT.Close(ctx)
		return nil, fmt.Errorf("instantiate wasi: %w", err)
	}

	lifeCtx, lifeCancel := context.WithCancel(context.Background())

	p := &PluginProvider{
		rt:         wRT,
		manifest:   expectedManifest,
		pluginID:   expectedManifest.ID,
		dataDir:    r.opts.DataDir,
		policy:     NewSecurityPolicy(hostApprovedHosts, r.opts.AllowLocalhostForTest),
		lifeCtx:    lifeCtx,
		lifeCancel: lifeCancel,
		cmdCh:      make(chan actorCmd, 64),
		wsNotify:   make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		stoppedCh:  make(chan struct{}),
	}
	p.ws = newWSManager(p.policy, func() {
		select {
		case p.wsNotify <- struct{}{}:
		default:
		}
	})

	if err := p.instantiateHostModule(ctx); err != nil {
		lifeCancel()
		_ = wRT.Close(ctx)
		return nil, err
	}

	t0 := time.Now()
	compiled, err := wRT.CompileModule(ctx, wasmBytes)
	if err != nil {
		lifeCancel()
		_ = wRT.Close(ctx)
		return nil, fmt.Errorf("compile wasm: %w", err)
	}
	p.metrics.CompileMS = time.Since(t0).Milliseconds()

	t1 := time.Now()
	modCfg := wazero.NewModuleConfig().
		WithName(expectedManifest.ID).
		WithFSConfig(wazero.NewFSConfig()).
		WithStdout(io.Discard).
		WithStderr(io.Discard)
	if _, hasInit := compiled.ExportedFunctions()["_initialize"]; hasInit {
		modCfg = modCfg.WithStartFunctions("_initialize")
	} else {
		modCfg = modCfg.WithStartFunctions()
	}
	mod, err := wRT.InstantiateModule(ctx, compiled, modCfg)
	if err != nil {
		lifeCancel()
		_ = wRT.Close(ctx)
		return nil, fmt.Errorf("instantiate wasm: %w", err)
	}
	p.metrics.InstantiateMS = time.Since(t1).Milliseconds()
	p.mod = mod

	p.fnAlloc = mod.ExportedFunction("vk_alloc")
	p.fnDealloc = mod.ExportedFunction("vk_dealloc")
	p.fnManifest = mod.ExportedFunction("vk_manifest")
	p.fnInit = mod.ExportedFunction("vk_init")
	p.fnPrewarm = mod.ExportedFunction("vk_prewarm")
	p.fnVerify = mod.ExportedFunction("vk_verify_auth")
	p.fnStart = mod.ExportedFunction("vk_session_start")
	p.fnFrame = mod.ExportedFunction("vk_audio_frame")
	p.fnFinish = mod.ExportedFunction("vk_session_finish")
	p.fnCancel = mod.ExportedFunction("vk_session_cancel")

	if p.fnAlloc == nil || p.fnDealloc == nil {
		lifeCancel()
		_ = wRT.Close(ctx)
		return nil, errors.New("wasm plugin missing required vk_alloc/vk_dealloc exports")
	}

	if expectedManifest.ID != "" {
		kv, err := NewKVStore(r.opts.DataDir, expectedManifest.ID)
		if err != nil {
			lifeCancel()
			_ = wRT.Close(ctx)
			return nil, err
		}
		p.kv = kv
		logsRoot := filepath.Join(r.opts.DataDir, "logs", "plugins")
		if logPath, err := ContainedJoin(logsRoot, expectedManifest.ID+".log"); err == nil {
			if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err == nil {
				if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
					p.logFile = f
				}
			}
		}
	}

	go p.actorLoop()

	// Refresh descriptive metadata from guest if exported, while enforcing host-approved
	// allowed_hosts as the strict upper bound (guest can only narrow, never expand).
	if p.fnManifest != nil {
		_ = p.execActor(ctx, func(callCtx context.Context, _ api.Module) error {
			res, err := p.fnManifest.Call(callCtx)
			if err != nil || len(res) == 0 || res[0] == 0 {
				return err
			}
			b, err := p.readAndFreeGuest(callCtx, res[0])
			if err != nil || len(b) == 0 {
				return err
			}
			var gm vktypes.PluginManifest
			if err := json.Unmarshal(b, &gm); err == nil {
				if p.manifest.ID == "" && ValidatePluginID(gm.ID) == nil {
					p.manifest.ID = gm.ID
					p.pluginID = gm.ID
				}
				if p.manifest.Name == "" {
					p.manifest.Name = gm.Name
				}
				if p.manifest.Version == "" {
					p.manifest.Version = gm.Version
				}
				if p.manifest.API == "" {
					p.manifest.API = gm.API
				}
				if p.manifest.Kind == "" {
					p.manifest.Kind = gm.Kind
				}
				effectiveHosts := IntersectAllowedHosts(hostApprovedHosts, gm.Net.AllowedHosts, r.opts.AllowLocalhostForTest)
				p.manifest.Net.AllowedHosts = effectiveHosts
				p.policy = NewSecurityPolicy(effectiveHosts, r.opts.AllowLocalhostForTest)
				p.ws.policy = p.policy
				if p.manifest.Audio.SampleRate == 0 {
					p.manifest.Audio = gm.Audio
				}
				if len(p.manifest.SettingsSchema) == 0 {
					p.manifest.SettingsSchema = gm.SettingsSchema
				}
			}
			return nil
		})
	}

	return p, nil
}

// Metrics returns compile, instantiate, and HTTP call counts for benchmarking.
func (p *PluginProvider) Metrics() LoadMetrics {
	m := p.metrics
	m.HTTPCalls = p.httpCalls.Load()
	return m
}

// deriveCallContext binds a single WASM guest invocation to both the plugin lifecycle
// context and the caller's context/deadline (defaulting to DefaultActorCallTime).
func (p *PluginProvider) deriveCallContext(callerCtx context.Context) (context.Context, context.CancelFunc) {
	if callerCtx == nil {
		return context.WithTimeout(p.lifeCtx, DefaultActorCallTime)
	}
	var callCtx context.Context
	var cancel context.CancelFunc
	if dl, ok := callerCtx.Deadline(); ok {
		callCtx, cancel = context.WithDeadline(p.lifeCtx, dl)
	} else {
		callCtx, cancel = context.WithTimeout(p.lifeCtx, DefaultActorCallTime)
	}
	stopLink := context.AfterFunc(callerCtx, cancel)
	return callCtx, func() {
		stopLink()
		cancel()
	}
}

func (p *PluginProvider) actorLoop() {
	defer close(p.stoppedCh)
	for {
		select {
		case <-p.stopCh:
			cleanCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			p.freeScratch(cleanCtx)
			cancel()
			return
		case <-p.lifeCtx.Done():
			return
		case cmd := <-p.cmdCh:
			callCtx, cancel := p.deriveCallContext(cmd.ctx)
			err := cmd.fn(callCtx, p.mod)
			cancel()
			cmd.done <- err
		case <-p.wsNotify:
			if p.sessionOn.Load() && p.fnFrame != nil {
				callCtx, cancel := context.WithTimeout(p.lifeCtx, 5*time.Second)
				_, _ = p.fnFrame.Call(callCtx, 0, 0, 0, 0)
				cancel()
			}
		}
	}
}

func (p *PluginProvider) execActor(ctx context.Context, fn func(ctx context.Context, mod api.Module) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	cmd := actorCmd{ctx: ctx, fn: fn, done: done}
	select {
	case p.cmdCh <- cmd:
	case <-p.stopCh:
		return errors.New("plugin closed")
	case <-p.lifeCtx.Done():
		return errors.New("plugin closed")
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-p.stopCh:
		return errors.New("plugin closed")
	case <-p.lifeCtx.Done():
		return errors.New("plugin closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *PluginProvider) ensureScratch(ctx context.Context, needed uint32) (uint32, error) {
	target := uint32(SessionScratchBytes)
	if needed > target {
		target = needed
	}
	if p.scratchPtr != 0 && p.scratchCap >= target {
		return p.scratchPtr, nil
	}
	p.freeScratch(ctx)
	res, err := p.fnAlloc.Call(ctx, uint64(target))
	if err != nil {
		return 0, err
	}
	if len(res) == 0 || res[0] == 0 {
		return 0, errors.New("guest vk_alloc returned null")
	}
	p.scratchPtr = uint32(res[0])
	p.scratchCap = target
	return p.scratchPtr, nil
}

func (p *PluginProvider) freeScratch(ctx context.Context) {
	if p.scratchPtr != 0 && p.fnDealloc != nil {
		_, _ = p.fnDealloc.Call(ctx, uint64(p.scratchPtr), uint64(p.scratchCap))
		p.scratchPtr = 0
		p.scratchCap = 0
	}
}

func (p *PluginProvider) writeBytesToGuest(ctx context.Context, data []byte) uint64 {
	if len(data) == 0 {
		return 0
	}
	res, err := p.fnAlloc.Call(ctx, uint64(len(data)))
	if err != nil || len(res) == 0 || res[0] == 0 {
		return 0
	}
	ptr := uint32(res[0])
	if !p.mod.Memory().Write(ptr, data) {
		_, _ = p.fnDealloc.Call(ctx, uint64(ptr), uint64(len(data)))
		return 0
	}
	return packPtrLen(ptr, uint32(len(data)))
}

func (p *PluginProvider) readGuest(ptr, length uint32) ([]byte, bool) {
	if length == 0 {
		return nil, true
	}
	b, ok := p.mod.Memory().Read(ptr, length)
	if !ok {
		return nil, false
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp, true
}

func (p *PluginProvider) readAndFreeGuest(ctx context.Context, packed uint64) ([]byte, error) {
	ptr, length := unpackPtrLen(packed)
	if ptr == 0 || length == 0 {
		return nil, nil
	}
	b, ok := p.readGuest(ptr, length)
	_, _ = p.fnDealloc.Call(ctx, uint64(ptr), uint64(length))
	if !ok {
		return nil, errors.New("guest memory read out of bounds")
	}
	return b, nil
}

func packPtrLen(ptr, length uint32) uint64 {
	return (uint64(ptr) << 32) | uint64(length)
}

func unpackPtrLen(v uint64) (uint32, uint32) {
	return uint32(v >> 32), uint32(v)
}

func (p *PluginProvider) instantiateHostModule(ctx context.Context) error {
	_, err := p.rt.NewHostModuleBuilder(HostModuleName).
		NewFunctionBuilder().WithFunc(p.hostHTTPRequest).Export("vk_http_request").
		NewFunctionBuilder().WithFunc(p.hostWSConnect).Export("vk_ws_connect").
		NewFunctionBuilder().WithFunc(p.hostWSSend).Export("vk_ws_send").
		NewFunctionBuilder().WithFunc(p.hostWSRecv).Export("vk_ws_recv").
		NewFunctionBuilder().WithFunc(p.hostWSClose).Export("vk_ws_close").
		NewFunctionBuilder().WithFunc(p.hostEmitPartial).Export("vk_emit_partial").
		NewFunctionBuilder().WithFunc(p.hostEmitFinal).Export("vk_emit_final").
		NewFunctionBuilder().WithFunc(p.hostEmitError).Export("vk_emit_error").
		NewFunctionBuilder().WithFunc(p.hostGetConfig).Export("vk_get_config").
		NewFunctionBuilder().WithFunc(p.hostGetAuth).Export("vk_get_auth").
		NewFunctionBuilder().WithFunc(p.hostKVGet).Export("vk_kv_get").
		NewFunctionBuilder().WithFunc(p.hostKVSet).Export("vk_kv_set").
		NewFunctionBuilder().WithFunc(p.hostLog).Export("vk_log").
		Instantiate(ctx)
	return err
}

func (p *PluginProvider) hostHTTPRequest(ctx context.Context, mod api.Module, reqPtr, reqLen uint32) uint64 {
	p.httpCalls.Add(1)
	raw, ok := mod.Memory().Read(reqPtr, reqLen)
	if !ok {
		return p.writeJSONResp(ctx, HTTPResponseDTO{Error: "invalid request memory range"})
	}
	var req HTTPRequestDTO
	if err := json.Unmarshal(raw, &req); err != nil {
		return p.writeJSONResp(ctx, HTTPResponseDTO{Error: err.Error()})
	}
	if _, err := p.policy.ValidateURL(req.URL, false); err != nil {
		return p.writeJSONResp(ctx, HTTPResponseDTO{Error: err.Error()})
	}
	var bodyReader io.Reader
	if req.BodyB64 != "" {
		b, err := base64.StdEncoding.DecodeString(req.BodyB64)
		if err != nil {
			return p.writeJSONResp(ctx, HTTPResponseDTO{Error: "invalid body_b64"})
		}
		bodyReader = bytes.NewReader(b)
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	timeout := 15 * time.Second
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, req.URL, bodyReader)
	if err != nil {
		return p.writeJSONResp(ctx, HTTPResponseDTO{Error: err.Error()})
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := p.policy.NewHTTPClient(timeout).Do(httpReq)
	if err != nil {
		return p.writeJSONResp(ctx, HTTPResponseDTO{Error: err.Error()})
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return p.writeJSONResp(ctx, HTTPResponseDTO{Status: resp.StatusCode, Error: err.Error()})
	}
	hdrs := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			hdrs[k] = vals[0]
		}
	}
	return p.writeJSONResp(ctx, HTTPResponseDTO{
		Status:  resp.StatusCode,
		Headers: hdrs,
		BodyB64: base64.StdEncoding.EncodeToString(body),
	})
}

func (p *PluginProvider) writeJSONResp(ctx context.Context, v any) uint64 {
	b, _ := json.Marshal(v)
	return p.writeBytesToGuest(ctx, b)
}

func (p *PluginProvider) hostWSConnect(ctx context.Context, mod api.Module, reqPtr, reqLen uint32) uint64 {
	raw, ok := mod.Memory().Read(reqPtr, reqLen)
	if !ok {
		return p.writeJSONResp(ctx, WSConnectResponseDTO{Error: "invalid request memory range"})
	}
	var req WSConnectRequestDTO
	if err := json.Unmarshal(raw, &req); err != nil {
		return p.writeJSONResp(ctx, WSConnectResponseDTO{Error: err.Error()})
	}
	id, err := p.ws.connect(ctx, req.URL, req.Headers, req.TimeoutMS)
	if err != nil {
		return p.writeJSONResp(ctx, WSConnectResponseDTO{Error: err.Error()})
	}
	return p.writeJSONResp(ctx, WSConnectResponseDTO{ConnID: id})
}

func (p *PluginProvider) hostWSSend(_ context.Context, mod api.Module, connID int64, msgType, ptr, length uint32) int32 {
	if length == 0 {
		return p.ws.send(connID, int32(msgType), nil)
	}
	b, ok := mod.Memory().Read(ptr, length)
	if !ok {
		return -4
	}
	return p.ws.send(connID, int32(msgType), b)
}

func (p *PluginProvider) hostWSRecv(ctx context.Context, _ api.Module, connID int64, timeoutMS uint32) uint64 {
	frame := p.ws.recv(connID, int32(timeoutMS))
	return p.writeBytesToGuest(ctx, frame)
}

func (p *PluginProvider) hostWSClose(_ context.Context, mod api.Module, connID int64, code, reasonPtr, reasonLen uint32) int32 {
	var reason string
	if reasonLen > 0 {
		if b, ok := mod.Memory().Read(reasonPtr, reasonLen); ok {
			reason = string(b)
		}
	}
	return p.ws.closeConn(connID, int32(code), reason)
}

func (p *PluginProvider) emit(evType vktypes.EventType, code int, text string) {
	p.stateMu.RLock()
	fn := p.onEvent
	sid := p.sessionID
	p.stateMu.RUnlock()
	if fn == nil {
		return
	}
	ev := vktypes.TranscriptEvent{
		ProviderID: p.pluginID,
		SessionID:  sid,
		Type:       evType,
		Code:       code,
	}
	if evType == vktypes.EventError {
		ev.Message = text
		ev.Retryable = code >= 500 || code == 429 || code == 0
	} else {
		ev.Text = text
	}
	fn(ev)
}

func (p *PluginProvider) hostEmitPartial(_ context.Context, mod api.Module, ptr, length uint32) {
	if b, ok := mod.Memory().Read(ptr, length); ok {
		p.emit(vktypes.EventPartial, 0, string(b))
	}
}

func (p *PluginProvider) hostEmitFinal(_ context.Context, mod api.Module, ptr, length uint32) {
	if b, ok := mod.Memory().Read(ptr, length); ok {
		p.emit(vktypes.EventFinal, 0, string(b))
	}
}

func (p *PluginProvider) hostEmitError(_ context.Context, mod api.Module, code, ptr, length uint32) {
	msg := ""
	if length > 0 {
		if b, ok := mod.Memory().Read(ptr, length); ok {
			msg = string(b)
		}
	}
	if code == 401 || code == 403 {
		p.emit(vktypes.EventAuthExpired, int(code), msg)
		return
	}
	p.emit(vktypes.EventError, int(code), msg)
}

func (p *PluginProvider) hostGetConfig(ctx context.Context, _ api.Module) uint64 {
	p.stateMu.RLock()
	b := p.cfgJSON
	p.stateMu.RUnlock()
	if len(b) == 0 {
		b = []byte("{}")
	}
	return p.writeBytesToGuest(ctx, b)
}

func (p *PluginProvider) hostGetAuth(ctx context.Context, _ api.Module) uint64 {
	p.stateMu.RLock()
	a := p.authStr
	p.stateMu.RUnlock()
	if a == "" {
		return 0
	}
	return p.writeBytesToGuest(ctx, []byte(a))
}

func (p *PluginProvider) hostKVGet(ctx context.Context, mod api.Module, kPtr, kLen uint32) uint64 {
	if p.kv == nil {
		return 0
	}
	kb, ok := mod.Memory().Read(kPtr, kLen)
	if !ok {
		return 0
	}
	v, found := p.kv.Get(string(kb))
	if !found {
		return 0
	}
	return p.writeBytesToGuest(ctx, []byte(v))
}

func (p *PluginProvider) hostKVSet(_ context.Context, mod api.Module, kPtr, kLen, vPtr, vLen uint32) int32 {
	if p.kv == nil {
		return -1
	}
	kb, ok := mod.Memory().Read(kPtr, kLen)
	if !ok {
		return -2
	}
	key := string(kb)
	var val string
	if vLen > 0 {
		vb, ok := mod.Memory().Read(vPtr, vLen)
		if !ok {
			return -2
		}
		val = string(vb)
	}
	if err := p.kv.Set(key, val); err != nil {
		return -3
	}
	return 0
}

func (p *PluginProvider) hostLog(_ context.Context, mod api.Module, level, ptr, length uint32) {
	if p.logFile == nil || length == 0 {
		return
	}
	b, ok := mod.Memory().Read(ptr, length)
	if !ok {
		return
	}
	entry := map[string]any{
		"ts":     time.Now().UTC().Format(time.RFC3339Nano),
		"plugin": p.pluginID,
		"level":  level,
		"msg":    string(b),
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line = append(line, '\n')
	p.logMu.Lock()
	_, _ = p.logFile.Write(line)
	p.logMu.Unlock()
}

// Manifest returns the plugin manifest.
func (p *PluginProvider) Manifest() vktypes.PluginManifest {
	return p.manifest
}

// Init stores config/auth and invokes guest vk_init.
func (p *PluginProvider) Init(cfg map[string]any, auth string) error {
	if cfg == nil {
		cfg = map[string]any{}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	p.stateMu.Lock()
	p.cfgJSON = b
	p.authStr = auth
	p.stateMu.Unlock()

	if p.fnInit == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return p.execActor(ctx, func(callCtx context.Context, _ api.Module) error {
		res, err := p.fnInit.Call(callCtx)
		if err != nil {
			return err
		}
		if len(res) > 0 && int32(res[0]) != 0 {
			return fmt.Errorf("vk_init failed with code %d", int32(res[0]))
		}
		return nil
	})
}

// Prewarm invokes guest vk_prewarm if exported.
func (p *PluginProvider) Prewarm(ctx context.Context) error {
	if p.fnPrewarm == nil {
		return nil
	}
	return p.execActor(ctx, func(callCtx context.Context, _ api.Module) error {
		res, err := p.fnPrewarm.Call(callCtx)
		if err != nil {
			return err
		}
		if len(res) > 0 && int32(res[0]) != 0 {
			return fmt.Errorf("vk_prewarm failed with code %d", int32(res[0]))
		}
		return nil
	})
}

// VerifyAuth invokes guest vk_verify_auth if exported.
func (p *PluginProvider) VerifyAuth(ctx context.Context, auth string) error {
	p.stateMu.Lock()
	p.authStr = auth
	p.stateMu.Unlock()
	if p.fnVerify == nil {
		return nil
	}
	return p.execActor(ctx, func(callCtx context.Context, _ api.Module) error {
		res, err := p.fnVerify.Call(callCtx)
		if err != nil {
			return err
		}
		if len(res) > 0 && int32(res[0]) != 0 {
			return fmt.Errorf("vk_verify_auth failed with code %d", int32(res[0]))
		}
		return nil
	})
}

// StartSession starts a streaming ASR session on the single-actor goroutine.
func (p *PluginProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	p.stateMu.Lock()
	p.sessionID = sessionID
	p.onEvent = onEvent
	p.stateMu.Unlock()

	err := p.execActor(ctx, func(callCtx context.Context, _ api.Module) error {
		if _, err := p.ensureScratch(callCtx, SessionScratchBytes); err != nil {
			return err
		}
		if p.fnStart != nil {
			res, err := p.fnStart.Call(callCtx)
			if err != nil {
				return err
			}
			if len(res) > 0 && int32(res[0]) != 0 {
				return fmt.Errorf("vk_session_start failed with code %d", int32(res[0]))
			}
		}
		p.sessionOn.Store(true)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &pluginSession{p: p}, nil
}

// Close cancels any in-flight guest call via lifeCancel, shuts down WebSockets,
// terminates the actor goroutine, closes the log file, and releases the wazero runtime.
func (p *PluginProvider) Close() error {
	var err error
	p.closeOnce.Do(func() {
		p.sessionOn.Store(false)
		p.ws.closeAll()
		// Cancel lifecycle context FIRST so any blocked guest call aborts via WithCloseOnContextDone(true).
		if p.lifeCancel != nil {
			p.lifeCancel()
		}
		close(p.stopCh)
		select {
		case <-p.stoppedCh:
			err = p.rt.Close(context.Background())
		case <-time.After(500 * time.Millisecond):
			// Force-close wazero runtime to interrupt unresponsive guest execution, then drain stoppedCh.
			err = p.rt.Close(context.Background())
			select {
			case <-p.stoppedCh:
			case <-time.After(time.Second):
			}
		}
		p.logMu.Lock()
		if p.logFile != nil {
			_ = p.logFile.Close()
			p.logFile = nil
		}
		p.logMu.Unlock()
	})
	return err
}

type pluginSession struct {
	p      *PluginProvider
	closed atomic.Bool
}

func (s *pluginSession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	if s.closed.Load() {
		return errors.New("session closed")
	}
	if s.p.fnFrame == nil {
		return nil
	}
	var payload []byte
	var flags uint32
	if len(frame.RawBytes) > 0 {
		payload = frame.RawBytes
		flags |= FrameFlagIsRawBytes
	} else if len(frame.PCM16) > 0 {
		payload = make([]byte, len(frame.PCM16)*2)
		for i, v := range frame.PCM16 {
			binary.LittleEndian.PutUint16(payload[i*2:], uint16(v))
		}
	}
	if frame.IsLast {
		flags |= FrameFlagIsLast
	}

	return s.p.execActor(ctx, func(callCtx context.Context, mod api.Module) error {
		var ptr uint32
		if len(payload) > 0 {
			var err error
			ptr, err = s.p.ensureScratch(callCtx, uint32(len(payload)))
			if err != nil {
				return err
			}
			if !mod.Memory().Write(ptr, payload) {
				return errors.New("failed writing audio frame to guest memory")
			}
		}
		res, err := s.p.fnFrame.Call(callCtx, uint64(ptr), uint64(len(payload)), uint64(flags), uint64(frame.FinalRange))
		if err != nil {
			return err
		}
		if len(res) > 0 && int32(res[0]) != 0 {
			return fmt.Errorf("vk_audio_frame failed with code %d", int32(res[0]))
		}
		return nil
	})
}

func (s *pluginSession) Finish(ctx context.Context) error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	defer s.p.sessionOn.Store(false)
	if s.p.fnFinish == nil {
		return nil
	}
	return s.p.execActor(ctx, func(callCtx context.Context, _ api.Module) error {
		res, err := s.p.fnFinish.Call(callCtx)
		if err != nil {
			return err
		}
		if len(res) > 0 && int32(res[0]) != 0 {
			return fmt.Errorf("vk_session_finish failed with code %d", int32(res[0]))
		}
		return nil
	})
}

func (s *pluginSession) Cancel() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	defer s.p.sessionOn.Store(false)
	if s.p.fnCancel == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.p.execActor(ctx, func(callCtx context.Context, _ api.Module) error {
		_, err := s.p.fnCancel.Call(callCtx)
		return err
	})
}
