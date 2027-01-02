// Package dsp provides pure-Go, zero-CGO speech DSP utilities (PCM16 metering,
// conversions, and streaming McAdams + WSOLA voiceprint anonymization) shared
// across desktop, server, and mobile/Android runtimes without desktop UI/audio
// capture dependencies.
package dsp

import (
	"encoding/binary"
	"math"
	"time"
)

const (
	// SampleRate is the unified speech capture sample rate (16 kHz).
	SampleRate = 16000
	// Channels is mono capture (1 channel).
	Channels = 1
	// FrameSamples is 20 ms at 16 kHz mono (320 int16 samples).
	FrameSamples = 320
	// FrameDuration is the duration of one PCM16 frame (20 ms).
	FrameDuration = 20 * time.Millisecond
	// SpeechLevelThreshold matches VoiceKey's normalized speech trigger threshold.
	SpeechLevelThreshold float32 = 0.3
	// FloorDBFS is mapped to normalized level 0.0.
	FloorDBFS = -50.0
	// CeilDBFS is mapped to normalized level 1.0.
	CeilDBFS = -10.0
)

// ComputeLevelDBFS calculates the RMS level in dBFS and maps [-50, -10] dBFS to [0, 1].
func ComputeLevelDBFS(pcm []int16) (level float32, dbfs float64) {
	if len(pcm) == 0 {
		return 0, -100.0
	}
	var sumSq float64
	for _, s := range pcm {
		f := float64(s) / 32768.0
		sumSq += f * f
	}
	rms := math.Sqrt(sumSq / float64(len(pcm)))
	if rms <= 1e-6 {
		return 0, -100.0
	}
	dbfs = 20.0 * math.Log10(rms)
	norm := (dbfs - FloorDBFS) / (CeilDBFS - FloorDBFS)
	if norm < 0 {
		norm = 0
	} else if norm > 1 {
		norm = 1
	}
	return float32(norm), dbfs
}

// IsSpeech reports whether normalized level exceeds SpeechLevelThreshold (0.3).
func IsSpeech(level float32) bool {
	return level > SpeechLevelThreshold
}

// Float32ToPCM16 converts normalized float32 samples in [-1, 1] into signed 16-bit PCM.
func Float32ToPCM16(src []float32, dst []int16) []int16 {
	if cap(dst) < len(src) {
		dst = make([]int16, len(src))
	} else {
		dst = dst[:len(src)]
	}
	for i, v := range src {
		if v > 1.0 {
			v = 1.0
		} else if v < -1.0 {
			v = -1.0
		}
		dst[i] = int16(math.Round(float64(v * 32767.0)))
	}
	return dst
}

// PCM16BytesToInt16 decodes little-endian signed 16-bit PCM bytes into int16 samples.
// Odd trailing bytes are ignored.
func PCM16BytesToInt16(b []byte) []int16 {
	n := len(b) / 2
	if n == 0 {
		return nil
	}
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(binary.LittleEndian.Uint16(b[i*2 : i*2+2]))
	}
	return out
}

// Int16ToPCM16Bytes encodes int16 samples into little-endian signed 16-bit PCM bytes.
func Int16ToPCM16Bytes(pcm []int16) []byte {
	if len(pcm) == 0 {
		return nil
	}
	out := make([]byte, len(pcm)*2)
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(s))
	}
	return out
}
