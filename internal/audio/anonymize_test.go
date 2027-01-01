package audio

import (
	"math"
	"testing"
)

func TestVoicePrivacyModeNormalization(t *testing.T) {
	if got := NormalizeVoicePrivacyMode("off"); got != VoicePrivacyOff {
		t.Fatalf("got %q, want off", got)
	}
	if got := NormalizeVoicePrivacyMode("strong"); got != VoicePrivacyStrong {
		t.Fatalf("got %q, want strong", got)
	}
	if got := NormalizeVoicePrivacyMode(""); got != VoicePrivacyStandard {
		t.Fatalf("got %q, want standard", got)
	}
	if a := NewVoiceAnonymizer(VoicePrivacyOff); a != nil {
		t.Fatalf("expected nil anonymizer for off mode")
	}
}

func TestVoiceAnonymizerSameDirectionSampling(t *testing.T) {
	upCount, downCount := 0, 0
	for i := 0; i < 64; i++ {
		a := NewVoiceAnonymizer(VoicePrivacyStandard)
		if a == nil {
			t.Fatal("expected non-nil anonymizer")
		}
		semi, alpha := a.Params()
		if semi > 0 {
			upCount++
			if alpha >= 1.0 || alpha < 0.79 || alpha > 0.87 {
				t.Fatalf("upward shift semi=%.2f paired with invalid alpha=%.3f", semi, alpha)
			}
		} else if semi < 0 {
			downCount++
			if alpha <= 1.0 || alpha < 1.11 || alpha > 1.17 {
				t.Fatalf("downward shift semi=%.2f paired with invalid alpha=%.3f", semi, alpha)
			}
		} else {
			t.Fatal("expected non-zero semitone shift")
		}
	}
	if upCount == 0 || downCount == 0 {
		t.Fatalf("expected both upward and downward random samples, got up=%d down=%d", upCount, downCount)
	}
}

func TestVoiceAnonymizerStreamingStabilityAndSilence(t *testing.T) {
	a := NewVoiceAnonymizerWithParams(-2.5, 1.15)
	// Silence frames stay quiet
	silent := make([]int16, FrameSamples)
	for i := 0; i < 5; i++ {
		out := a.ProcessFrame(silent)
		if len(out) != FrameSamples {
			t.Fatalf("len=%d, want %d", len(out), FrameSamples)
		}
		lvl, _ := ComputeLevelDBFS(out)
		if lvl > 0.01 {
			t.Fatalf("silence produced unexpected level %f", lvl)
		}
	}

	// Voiced synthetic harmonic speech (F0=200 Hz + formants)
	var nonZero int
	for f := 0; f < 30; f++ {
		fr := make([]int16, FrameSamples)
		for i := 0; i < FrameSamples; i++ {
			tm := float64(f*FrameSamples+i) / float64(SampleRate)
			v := 0.35*math.Sin(2*math.Pi*200*tm) + 0.25*math.Sin(2*math.Pi*600*tm) + 0.15*math.Sin(2*math.Pi*1800*tm)
			fr[i] = int16(v * 20000)
		}
		out := a.ProcessFrame(fr)
		if len(out) != FrameSamples {
			t.Fatalf("frame %d len=%d, want %d", f, len(out), FrameSamples)
		}
		for _, s := range out {
			if s != 0 {
				nonZero++
			}
		}
	}
	if nonZero < 5000 {
		t.Fatalf("expected substantial voiced output, got only %d non-zero samples", nonZero)
	}
}

func BenchmarkVoiceAnonymizerFrame(b *testing.B) {
	a := NewVoiceAnonymizerWithParams(-2.5, 1.15)
	fr := make([]int16, FrameSamples)
	for i := 0; i < FrameSamples; i++ {
		tm := float64(i) / float64(SampleRate)
		fr[i] = int16((0.35*math.Sin(2*math.Pi*220*tm) + 0.2*math.Sin(2*math.Pi*880*tm)) * 20000)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = a.ProcessFrame(fr)
	}
}
