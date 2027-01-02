package vkplugin

import (
	"context"
	"fmt"
	"sync"

	"github.com/fumayulaa/voicekey-go/internal/opus"
)

// frameEncoder adapts arbitrary-sized incoming 16 kHz mono PCM16 slices into
// properly framed and optionally Opus-encoded EncodedFrames matching a child
// Provider's AudioSpec. Each provider slot gets its own isolated encoder instance.
type frameEncoder struct {
	mu           sync.Mutex
	spec         AudioSpec
	frameSamples int
	buf          []int16
	seq          uint32
	enc          *opus.Encoder
	closed       bool
}

func newFrameEncoder(ctx context.Context, spec AudioSpec) (*frameEncoder, error) {
	if spec.SampleRate <= 0 {
		spec.SampleRate = 16000
	}
	if spec.Channels <= 0 {
		spec.Channels = 1
	}
	if spec.FrameMS <= 0 {
		spec.FrameMS = 20
	}
	if spec.Codec == "" {
		spec.Codec = CodecPCM16
	}
	fe := &frameEncoder{
		spec:         spec,
		frameSamples: spec.SamplesPerFrame(),
	}
	if spec.Codec == CodecOpus {
		app := opus.AppVoIP
		if spec.OpusApp == OpusAppAudio {
			app = opus.AppAudio
		}
		enc, err := opus.NewEncoder(ctx, opus.Config{
			SampleRate: spec.SampleRate,
			Channels:   spec.Channels,
			App:        app,
			Bitrate:    spec.Bitrate,
			Complexity: spec.Complexity,
			VBR:        spec.VBR,
		})
		if err != nil {
			return nil, fmt.Errorf("vkplugin: init opus encoder: %w", err)
		}
		fe.enc = enc
	}
	return fe, nil
}

// Feed accepts any number of 16 kHz mono PCM16 samples and returns 0 or more
// complete encoded frames aligned to spec.FrameMS.
func (f *frameEncoder) Feed(ctx context.Context, pcm []int16) ([]EncodedFrame, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || len(pcm) == 0 {
		return nil, nil
	}
	f.buf = append(f.buf, pcm...)
	var out []EncodedFrame
	for len(f.buf) >= f.frameSamples {
		chunk := make([]int16, f.frameSamples)
		copy(chunk, f.buf[:f.frameSamples])
		f.buf = f.buf[f.frameSamples:]
		fr, err := f.encodeChunkLocked(ctx, chunk, false)
		if err != nil {
			return out, err
		}
		out = append(out, fr)
	}
	return out, nil
}

// Flush pads any remaining partial frame (< FrameSamples) with trailing zeros
// and emits a final EncodedFrame (if any buffered samples remain).
func (f *frameEncoder) Flush(ctx context.Context) ([]EncodedFrame, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || len(f.buf) == 0 {
		return nil, nil
	}
	chunk := make([]int16, f.frameSamples)
	copy(chunk, f.buf)
	f.buf = nil
	fr, err := f.encodeChunkLocked(ctx, chunk, true)
	if err != nil {
		return nil, err
	}
	return []EncodedFrame{fr}, nil
}

func (f *frameEncoder) encodeChunkLocked(ctx context.Context, chunk []int16, isLast bool) (EncodedFrame, error) {
	f.seq++
	fr := EncodedFrame{
		Seq:    f.seq,
		PCM16:  chunk,
		IsLast: isLast,
	}
	if f.spec.Codec == CodecOpus && f.enc != nil {
		raw, finalRange, err := f.enc.Encode(ctx, chunk)
		if err != nil {
			return EncodedFrame{}, fmt.Errorf("vkplugin: opus encode seq=%d: %w", f.seq, err)
		}
		fr.RawBytes = raw
		fr.FinalRange = finalRange
	}
	return fr, nil
}

func (f *frameEncoder) Close(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	f.buf = nil
	if f.enc != nil {
		err := f.enc.Close(ctx)
		f.enc = nil
		return err
	}
	return nil
}
