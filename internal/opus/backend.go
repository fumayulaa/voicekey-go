package opus

import (
	"context"
	"sync"
)

// NativeEncoderBackend is an optional platform-native Opus encoder backend
// (for example, static ARM64 NEON libopus on Android where wazero's JIT
// compiler is unavailable and WASM interpreter latency is ~60ms/frame).
type NativeEncoderBackend interface {
	Encode(pcm []int16) ([]byte, uint32, error)
	Close() error
}

// NativeEncoderFactory creates a NativeEncoderBackend for the requested Config.
type NativeEncoderFactory func(cfg Config) (NativeEncoderBackend, error)

var (
	nativeFactoryMu sync.RWMutex
	nativeFactory   NativeEncoderFactory
)

// RegisterNativeFactory registers an optional native Opus encoder backend.
func RegisterNativeFactory(fn NativeEncoderFactory) {
	nativeFactoryMu.Lock()
	nativeFactory = fn
	nativeFactoryMu.Unlock()
}

func tryNewNativeBackend(cfg Config) (NativeEncoderBackend, bool, error) {
	nativeFactoryMu.RLock()
	fn := nativeFactory
	nativeFactoryMu.RUnlock()
	if fn == nil {
		return nil, false, nil
	}
	b, err := fn(cfg)
	return b, true, err
}

// BackendName reports which Opus encoder backend will be used ("native-cgo" or "wazero-wasm").
func BackendName() string {
	nativeFactoryMu.RLock()
	has := nativeFactory != nil
	nativeFactoryMu.RUnlock()
	if has {
		return "native-cgo"
	}
	return "wazero-wasm"
}

// PrewarmRuntime eagerly initializes the active Opus backend.
func PrewarmRuntime(ctx context.Context) error {
	nativeFactoryMu.RLock()
	has := nativeFactory != nil
	nativeFactoryMu.RUnlock()
	if has {
		return nil
	}
	return initRuntime(ctx)
}
