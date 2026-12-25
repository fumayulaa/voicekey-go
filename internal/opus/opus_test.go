package opus

import (
	"context"
	"math"
	"testing"
)

func synthSine(freq float64, samples int) []int16 {
	out := make([]int16, samples)
	for i := range out {
		out[i] = int16(math.Sin(2*math.Pi*freq*float64(i)/16000.0) * 12000)
	}
	return out
}

func TestOpusAllFourChannelProfiles(t *testing.T) {
	ctx := context.Background()
	frame := synthSine(440.0, 320) // 20ms @ 16kHz

	cases := []struct {
		name string
		cfg  Config
		cbr  bool
	}{
		{"doubao_voip_16k", Config{SampleRate: 16000, Channels: 1, App: AppVoIP, Bitrate: 16000, Complexity: 5, VBR: true}, false},
		{"wetype_audio_64k", Config{SampleRate: 16000, Channels: 1, App: AppAudio, Bitrate: 64000, Complexity: 9, VBR: true}, false},
		{"sogou_audio_16k", Config{SampleRate: 16000, Channels: 1, App: AppAudio, Bitrate: 16000, Complexity: 5, VBR: true}, false},
		{"baidu_audio_32k_cbr", Config{SampleRate: 16000, Channels: 1, App: AppAudio, Bitrate: 32000, Complexity: 10, VBR: false}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enc, err := NewEncoder(ctx, tc.cfg)
			if err != nil {
				t.Fatalf("NewEncoder failed: %v", err)
			}
			defer enc.Close(ctx)

			var seenNonZeroRange bool
			for i := 0; i < 10; i++ {
				pkt, rng, err := enc.Encode(ctx, frame)
				if err != nil {
					t.Fatalf("Encode iter %d failed: %v", i, err)
				}
				if len(pkt) == 0 {
					t.Fatalf("empty packet on iter %d", i)
				}
				if rng != 0 {
					seenNonZeroRange = true
				}
				if tc.cbr && len(pkt) != 80 { // 32000 bps * 0.02s / 8 = 80 bytes exact CBR!
					t.Fatalf("expected exact 80B CBR packet for Baidu 32kbps 20ms, got %dB", len(pkt))
				}
			}
			if !seenNonZeroRange {
				t.Fatalf("expected non-zero OPUS_GET_FINAL_RANGE")
			}
		})
	}
}
