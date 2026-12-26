package audio

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
)

func TestComputeLevelAndSpeechThreshold(t *testing.T) {
	silent := make([]int16, FrameSamples)
	lvl, db := ComputeLevelDBFS(silent)
	if lvl != 0 || db > -90 {
		t.Fatalf("expected silent frame lvl=0 db<=-90, got lvl=%.3f db=%.2f", lvl, db)
	}
	if IsSpeech(lvl) {
		t.Fatal("silent frame should not trigger speech")
	}

	loud := make([]int16, FrameSamples)
	for i := range loud {
		loud[i] = int16(12000 * math.Sin(2*math.Pi*440*float64(i)/SampleRate))
	}
	lvl, db = ComputeLevelDBFS(loud)
	if !IsSpeech(lvl) {
		t.Fatalf("expected loud sine to exceed threshold 0.3, got lvl=%.3f db=%.2f", lvl, db)
	}
}

func TestPrerollRingAndLeadPacer(t *testing.T) {
	ring := NewPrerollRing(3)
	for i := int16(1); i <= 5; i++ {
		ring.Push([]int16{i})
	}
	if ring.Len() != 3 {
		t.Fatalf("expected len=3, got %d", ring.Len())
	}
	drained := ring.Drain()
	if len(drained) != 3 || drained[0][0] != 3 || drained[2][0] != 5 {
		t.Fatalf("unexpected drained order: %v", drained)
	}
	if ring.Len() != 0 {
		t.Fatal("expected ring empty after Drain")
	}

	pacer := NewLeadPacer(LeadZeroFrames, 0)
	var count int
	if err := pacer.SendLead(context.Background(), func(pcm []int16) error {
		if len(pcm) != FrameSamples {
			t.Fatalf("expected %d samples, got %d", FrameSamples, len(pcm))
		}
		count++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != LeadZeroFrames {
		t.Fatalf("expected %d lead zero frames, got %d", LeadZeroFrames, count)
	}
}

func TestMyGoCaptureSlicesExact320SampleFrames(t *testing.T) {
	// 1000 samples at 16 kHz mono -> should produce exactly 3 frames of 320 samples (960 total).
	samples := make([]float32, 1000)
	for i := range samples {
		samples[i] = float32(0.5 * math.Sin(2*math.Pi*440*float64(i)/SampleRate))
	}
	cap := NewMyGoCapture("")
	cap.Backend = audiocapture.NewSliceBackend(audiocapture.PresetSpeech, samples)

	var mu sync.Mutex
	var frames int
	var gotSizes []int
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := cap.Start(ctx, func(pcm []int16, _ float32) {
		mu.Lock()
		frames++
		gotSizes = append(gotSizes, len(pcm))
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := frames
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = cap.Stop()

	mu.Lock()
	defer mu.Unlock()
	if frames != 3 {
		t.Fatalf("expected 3 exact 320-sample frames, got %d (%v)", frames, gotSizes)
	}
	for i, sz := range gotSizes {
		if sz != FrameSamples {
			t.Fatalf("frame %d has %d samples, want %d", i, sz, FrameSamples)
		}
	}
}

func TestIsVirtualLoopbackName(t *testing.T) {
	virtuals := []string{
		"BlackHole 2ch",
		"VB-Audio CABLE Output",
		"PICO Virtual Microphone",
		"Virtual Desktop Mic",
		"CrossDesk Microphone",
	}
	for _, name := range virtuals {
		if !IsVirtualLoopbackName(name) {
			t.Errorf("expected %q to be detected as virtual loopback mic", name)
		}
	}
	reals := []string{
		"MacBook Air麦克风",
		"AirPods Pro",
		"USB Condenser Microphone",
	}
	for _, name := range reals {
		if IsVirtualLoopbackName(name) {
			t.Errorf("expected %q to be treated as real mic", name)
		}
	}
}
