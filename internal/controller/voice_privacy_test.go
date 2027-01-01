package controller_test

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/controller"
	"github.com/fumayulaa/voicekey-go/internal/providers"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type stubCapture struct {
	mu      sync.Mutex
	onFrame func(pcm []int16, level float32)
}

func (c *stubCapture) Start(_ context.Context, onFrame func(pcm []int16, level float32)) error {
	c.mu.Lock()
	c.onFrame = onFrame
	c.mu.Unlock()
	return nil
}

func (c *stubCapture) Stop() error {
	c.mu.Lock()
	c.onFrame = nil
	c.mu.Unlock()
	return nil
}

func (c *stubCapture) Emit(pcm []int16) {
	c.mu.Lock()
	fn := c.onFrame
	c.mu.Unlock()
	if fn != nil {
		lvl, _ := audio.ComputeLevelDBFS(pcm)
		fn(pcm, lvl)
	}
}

type capturePCMProvider struct {
	id   string
	kind string

	mu     sync.Mutex
	frames [][]int16
}

func (p *capturePCMProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:   p.id,
		Name: p.id,
		Kind: p.kind,
		Audio: vktypes.AudioSpec{
			Codec:      vktypes.CodecPCM16,
			SampleRate: 16000,
			FrameMS:    20,
		},
	}
}

func (p *capturePCMProvider) Init(map[string]any, string) error        { return nil }
func (p *capturePCMProvider) Prewarm(context.Context) error            { return nil }
func (p *capturePCMProvider) VerifyAuth(context.Context, string) error { return nil }
func (p *capturePCMProvider) Close() error                             { return nil }
func (p *capturePCMProvider) StartSession(_ context.Context, _ string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	return &capturePCMSession{p: p, onEvent: onEvent}, nil
}

type capturePCMSession struct {
	p       *capturePCMProvider
	onEvent func(vktypes.TranscriptEvent)
}

func (s *capturePCMSession) PushFrame(_ context.Context, fr vktypes.EncodedFrame) error {
	cp := make([]int16, len(fr.PCM16))
	copy(cp, fr.PCM16)
	s.p.mu.Lock()
	s.p.frames = append(s.p.frames, cp)
	s.p.mu.Unlock()
	return nil
}

func (s *capturePCMSession) Finish(context.Context) error {
	s.onEvent(vktypes.TranscriptEvent{ProviderID: s.p.id, Type: vktypes.EventFinal, Text: "ok"})
	return nil
}

func (s *capturePCMSession) Cancel() error { return nil }

func synthVoiceFrame(frameIdx int) []int16 {
	out := make([]int16, audio.FrameSamples)
	for i := range out {
		t := float64(frameIdx*audio.FrameSamples+i) / 16000.0
		v := 0.35*math.Sin(2*math.Pi*160*t) + 0.2*math.Sin(2*math.Pi*480*t) + 0.1*math.Sin(2*math.Pi*1200*t)
		out[i] = int16(v * 20000)
	}
	return out
}

func framesEqual(a, b []int16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestVoicePrivacyCloudAnonymizedOfflineUntouched(t *testing.T) {
	capDev := &stubCapture{}
	cloudA := &capturePCMProvider{id: "cloudA", kind: "cloud"}
	cloudB := &capturePCMProvider{id: "cloudB", kind: "cloud"}
	localOff := &capturePCMProvider{id: "offlineA", kind: "offline"}

	cfg := controller.DefaultSettings()
	cfg.ActiveProviderID = "all"
	cfg.PickMode = true
	cfg.MultiProviderIDs = []string{"cloudA", "cloudB", "offlineA"}
	cfg.VoicePrivacyMode = audio.VoicePrivacyStandard

	ctl := controller.NewController(controller.Config{
		Capture:   capDev,
		Providers: []vktypes.Provider{cloudA, cloudB, localOff},
		Settings:  cfg,
	})

	ctx := context.Background()
	if err := ctl.StartSession(ctx, false); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	rawFrames := make([][]int16, 12)
	for i := range rawFrames {
		rawFrames[i] = synthVoiceFrame(i)
		capDev.Emit(rawFrames[i])
	}
	time.Sleep(40 * time.Millisecond)
	if err := ctl.StopRecording(ctx); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	cloudA.mu.Lock()
	aFrames := cloudA.frames
	cloudA.mu.Unlock()
	cloudB.mu.Lock()
	bFrames := cloudB.frames
	cloudB.mu.Unlock()
	localOff.mu.Lock()
	oFrames := localOff.frames
	localOff.mu.Unlock()

	if len(aFrames) != len(rawFrames) || len(bFrames) != len(rawFrames) || len(oFrames) != len(rawFrames) {
		t.Fatalf("frame counts mismatch: cloudA=%d cloudB=%d offline=%d want=%d", len(aFrames), len(bFrames), len(oFrames), len(rawFrames))
	}

	// Offline provider MUST receive bit-identical raw PCM.
	for i := range rawFrames {
		if !framesEqual(oFrames[i], rawFrames[i]) {
			t.Fatalf("offline frame %d was modified; expected raw PCM", i)
		}
	}

	// Cloud providers MUST receive anonymized PCM (different from raw),
	// and concurrent cloud providers in the same session MUST receive identical anonymized frames.
	diffCount := 0
	for i := range rawFrames {
		if !framesEqual(aFrames[i], bFrames[i]) {
			t.Fatalf("cloudA and cloudB frame %d diverged in same session", i)
		}
		if !framesEqual(aFrames[i], rawFrames[i]) {
			diffCount++
		}
	}
	if diffCount == 0 {
		t.Fatal("cloud providers received unmodified raw PCM in standard voicePrivacyMode")
	}
}

func TestVoicePrivacySettingsAndDoubaoDefaults(t *testing.T) {
	def := settings.DefaultSettings()
	if def.VoicePrivacyMode != settings.VoicePrivacyStandard {
		t.Fatalf("DefaultSettings().VoicePrivacyMode = %q, want %q", def.VoicePrivacyMode, settings.VoicePrivacyStandard)
	}
	var legacy settings.Settings
	legacy.Sanitize()
	if legacy.VoicePrivacyMode != settings.VoicePrivacyStandard {
		t.Fatalf("Sanitize() on legacy empty VoicePrivacyMode = %q, want %q", legacy.VoicePrivacyMode, settings.VoicePrivacyStandard)
	}
	legacy.VoicePrivacyMode = "off"
	legacy.Sanitize()
	if legacy.VoicePrivacyMode != settings.VoicePrivacyOff {
		t.Fatalf("Sanitize() on off = %q, want %q", legacy.VoicePrivacyMode, settings.VoicePrivacyOff)
	}

	dp := providers.NewDoubaoProvider(t.TempDir())
	if dp.Manifest().Audio.Bitrate != 24000 {
		t.Fatalf("Doubao bitrate = %d, want 24000", dp.Manifest().Audio.Bitrate)
	}
	if !dp.EnableASRThreePass {
		t.Fatal("Doubao EnableASRThreePass = false, want true")
	}
}
