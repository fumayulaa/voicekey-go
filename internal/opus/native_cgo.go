//go:build cgo && nativeopus

package opus

/*
#include <opus.h>
#include <stdint.h>

static int vk_c_opus_ctl_int(OpusEncoder *enc, int req, int32_t val) {
    return opus_encoder_ctl(enc, req, val);
}

static int vk_c_opus_get_final_range(OpusEncoder *enc, uint32_t *out) {
    return opus_encoder_ctl(enc, OPUS_GET_FINAL_RANGE(out));
}
*/
import "C"
import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

func init() {
	RegisterNativeFactory(newNativeCGOEncoder)
}

type nativeCGOEncoder struct {
	mu       sync.Mutex
	enc      *C.OpusEncoder
	channels int
	outBuf   []byte
}

func newNativeCGOEncoder(cfg Config) (NativeEncoderBackend, error) {
	if cfg.SampleRate <= 0 {
		cfg.SampleRate = 16000
	}
	if cfg.Channels <= 0 {
		cfg.Channels = 1
	}
	app := C.OPUS_APPLICATION_AUDIO
	if cfg.App == AppVoIP {
		app = C.OPUS_APPLICATION_VOIP
	}
	var errCode C.int
	enc := C.opus_encoder_create(C.opus_int32(cfg.SampleRate), C.int(cfg.Channels), C.int(app), &errCode)
	if enc == nil || errCode != C.OPUS_OK {
		return nil, fmt.Errorf("native opus_encoder_create failed: code=%d", int(errCode))
	}
	if cfg.Bitrate > 0 {
		C.vk_c_opus_ctl_int(enc, C.OPUS_SET_BITRATE_REQUEST, C.int32_t(cfg.Bitrate))
	}
	comp := cfg.Complexity
	if comp <= 0 {
		comp = 5
	}
	if comp > 10 {
		comp = 10
	}
	C.vk_c_opus_ctl_int(enc, C.OPUS_SET_COMPLEXITY_REQUEST, C.int32_t(comp))
	vbr := C.int32_t(0)
	if cfg.VBR {
		vbr = 1
	}
	C.vk_c_opus_ctl_int(enc, C.OPUS_SET_VBR_REQUEST, vbr)

	return &nativeCGOEncoder{
		enc:      enc,
		channels: cfg.Channels,
		outBuf:   make([]byte, 4000),
	}, nil
}

func (n *nativeCGOEncoder) Encode(pcm []int16) ([]byte, uint32, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.enc == nil {
		return nil, 0, errors.New("native opus encoder closed")
	}
	frameSize := len(pcm) / n.channels
	if frameSize <= 0 {
		return nil, 0, fmt.Errorf("invalid pcm frame size %d", frameSize)
	}
	nBytes := C.opus_encode(
		n.enc,
		(*C.opus_int16)(unsafe.Pointer(&pcm[0])),
		C.int(frameSize),
		(*C.uchar)(unsafe.Pointer(&n.outBuf[0])),
		C.opus_int32(len(n.outBuf)),
	)
	if nBytes < 0 {
		return nil, 0, fmt.Errorf("native opus_encode error: %d", int(nBytes))
	}
	var finalRange C.uint32_t
	C.vk_c_opus_get_final_range(n.enc, &finalRange)

	out := make([]byte, int(nBytes))
	copy(out, n.outBuf[:int(nBytes)])
	return out, uint32(finalRange), nil
}

func (n *nativeCGOEncoder) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.enc != nil {
		C.opus_encoder_destroy(n.enc)
		n.enc = nil
	}
	return nil
}
