package opus

import (
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed libopus.wasm
var libopusWASM []byte

type Application int32

const (
	AppVoIP  Application = 2048
	AppAudio Application = 2049
)

type Config struct {
	SampleRate int
	Channels   int
	App        Application
	Bitrate    int
	Complexity int
	VBR        bool
}

var (
	rtOnce    sync.Once
	sharedRT  wazero.Runtime
	compiledM wazero.CompiledModule
	rtInitErr error
)

func initRuntime(ctx context.Context) error {
	rtOnce.Do(func() {
		cfg := wazero.NewRuntimeConfig()
		sharedRT = wazero.NewRuntimeWithConfig(ctx, cfg)
		if _, err := wasi_snapshot_preview1.Instantiate(ctx, sharedRT); err != nil {
			rtInitErr = fmt.Errorf("opus wasi instantiate: %w", err)
			return
		}
		var err error
		compiledM, err = sharedRT.CompileModule(ctx, libopusWASM)
		if err != nil {
			rtInitErr = fmt.Errorf("opus compile wasm: %w", err)
			return
		}
	})
	return rtInitErr
}

type Encoder struct {
	mu          sync.Mutex
	native      NativeEncoderBackend
	mod         api.Module
	fnAlloc     api.Function
	fnFree      api.Function
	fnEncode    api.Function
	fnDestroy   api.Function
	encPtr      uint32
	pcmPtr      uint32
	outPtr      uint32
	rngPtr      uint32
	maxSamples  int
	maxOutBytes int
	channels    int
}

func NewEncoder(ctx context.Context, cfg Config) (*Encoder, error) {
	if cfg.SampleRate == 0 {
		cfg.SampleRate = 16000
	}
	if cfg.Channels == 0 {
		cfg.Channels = 1
	}
	if cfg.App == 0 {
		cfg.App = AppAudio
	}
	if cfg.Complexity == 0 {
		cfg.Complexity = 5
	}
	if nb, ok, err := tryNewNativeBackend(cfg); ok {
		if err != nil {
			return nil, err
		}
		return &Encoder{native: nb, channels: cfg.Channels}, nil
	}
	if err := initRuntime(ctx); err != nil {
		return nil, err
	}

	mcfg := wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize")
	mod, err := sharedRT.InstantiateModule(ctx, compiledM, mcfg)
	if err != nil {
		return nil, fmt.Errorf("opus instantiate: %w", err)
	}

	fnAlloc := mod.ExportedFunction("vk_opus_alloc")
	fnFree := mod.ExportedFunction("vk_opus_free")
	fnCreate := mod.ExportedFunction("vk_opus_encoder_create")
	fnEncode := mod.ExportedFunction("vk_opus_encode")
	fnDestroy := mod.ExportedFunction("vk_opus_encoder_destroy")
	if fnAlloc == nil || fnFree == nil || fnCreate == nil || fnEncode == nil || fnDestroy == nil {
		_ = mod.Close(ctx)
		return nil, errors.New("opus wasm missing required exports")
	}

	vbrFlag := uint64(0)
	if cfg.VBR {
		vbrFlag = 1
	}
	res, err := fnCreate.Call(ctx,
		uint64(uint32(cfg.SampleRate)),
		uint64(uint32(cfg.Channels)),
		uint64(uint32(cfg.App)),
		uint64(uint32(cfg.Bitrate)),
		uint64(uint32(cfg.Complexity)),
		vbrFlag,
	)
	if err != nil || len(res) == 0 || res[0] == 0 {
		_ = mod.Close(ctx)
		return nil, fmt.Errorf("opus_encoder_create failed (err=%v)", err)
	}
	encPtr := uint32(res[0])

	maxSamples := (cfg.SampleRate / 1000) * 60 // up to 60ms frame
	maxOutBytes := 4000

	alloc := func(sz int) (uint32, error) {
		r, err := fnAlloc.Call(ctx, uint64(uint32(sz)))
		if err != nil || len(r) == 0 || r[0] == 0 {
			return 0, fmt.Errorf("opus malloc(%d) failed: %v", sz, err)
		}
		return uint32(r[0]), nil
	}

	pcmPtr, err := alloc(maxSamples * cfg.Channels * 2)
	if err != nil {
		_ = mod.Close(ctx)
		return nil, err
	}
	outPtr, err := alloc(maxOutBytes)
	if err != nil {
		_ = mod.Close(ctx)
		return nil, err
	}
	rngPtr, err := alloc(4)
	if err != nil {
		_ = mod.Close(ctx)
		return nil, err
	}

	return &Encoder{
		mod:         mod,
		fnAlloc:     fnAlloc,
		fnFree:      fnFree,
		fnEncode:    fnEncode,
		fnDestroy:   fnDestroy,
		encPtr:      encPtr,
		pcmPtr:      pcmPtr,
		outPtr:      outPtr,
		rngPtr:      rngPtr,
		maxSamples:  maxSamples,
		maxOutBytes: maxOutBytes,
		channels:    cfg.Channels,
	}, nil
}

// Encode encodes one PCM16 frame (e.g. 320 samples = 20ms @ 16kHz mono) and returns the Opus packet and OPUS_GET_FINAL_RANGE.
func (e *Encoder) Encode(ctx context.Context, pcm []int16) ([]byte, uint32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.native != nil {
		return e.native.Encode(pcm)
	}
	if e.mod == nil {
		return nil, 0, errors.New("opus encoder closed")
	}
	frameSize := len(pcm) / e.channels
	if frameSize <= 0 || frameSize > e.maxSamples {
		return nil, 0, fmt.Errorf("invalid pcm frame size %d", frameSize)
	}

	mem := e.mod.Memory()
	buf, ok := mem.Read(e.pcmPtr, uint32(len(pcm)*2))
	if !ok {
		return nil, 0, errors.New("opus wasm pcm buffer out of bounds")
	}
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(s))
	}

	res, err := e.fnEncode.Call(ctx,
		uint64(e.encPtr),
		uint64(e.pcmPtr),
		uint64(uint32(frameSize)),
		uint64(e.outPtr),
		uint64(uint32(e.maxOutBytes)),
		uint64(e.rngPtr),
	)
	if err != nil {
		return nil, 0, fmt.Errorf("opus encode call: %w", err)
	}
	n := int32(uint32(res[0]))
	if n < 0 {
		return nil, 0, fmt.Errorf("opus_encode error code %d", n)
	}
	raw, ok := mem.Read(e.outPtr, uint32(n))
	if !ok {
		return nil, 0, errors.New("opus output read out of bounds")
	}
	pkt := make([]byte, n)
	copy(pkt, raw)

	finalRange, ok := mem.ReadUint32Le(e.rngPtr)
	if !ok {
		return nil, 0, errors.New("opus final_range read failed")
	}
	return pkt, finalRange, nil
}

func (e *Encoder) Close(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.native != nil {
		err := e.native.Close()
		e.native = nil
		return err
	}
	if e.mod == nil {
		return nil
	}
	_, _ = e.fnDestroy.Call(ctx, uint64(e.encPtr))
	_, _ = e.fnFree.Call(ctx, uint64(e.pcmPtr))
	_, _ = e.fnFree.Call(ctx, uint64(e.outPtr))
	_, _ = e.fnFree.Call(ctx, uint64(e.rngPtr))
	err := e.mod.Close(ctx)
	e.mod = nil
	return err
}
