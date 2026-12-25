package audio

import (
	"math"
	"sync"

	mygoaudio "github.com/egoist/mygo/audio"
)

// SoundEvent identifies the session cue to play (matches VoiceKey sound.rs).
type SoundEvent uint8

const (
	SoundStart SoundEvent = iota
	SoundProcessing
	SoundError
)

// SoundCuePlayer plays synthesized/WAV session cues via github.com/egoist/mygo/audio.
type SoundCuePlayer struct {
	mu      sync.Mutex
	enabled bool
	sounds  map[SoundEvent]*mygoaudio.Sound
}

// NewSoundCuePlayer creates a cue player with built-in gentle chimes synthesized
// in memory so zero external audio files are required.
func NewSoundCuePlayer(enabled bool) *SoundCuePlayer {
	return &SoundCuePlayer{
		enabled: enabled,
		sounds: map[SoundEvent]*mygoaudio.Sound{
			SoundStart:      synthesizeChime(880.0, 0.08, 0.18),
			SoundProcessing: synthesizeChime(587.33, 0.09, 0.15),
			SoundError:      synthesizeChime(293.66, 0.16, 0.20),
		},
	}
}

// SetEnabled enables or mutes all cue playback.
func (p *SoundCuePlayer) SetEnabled(v bool) {
	p.mu.Lock()
	p.enabled = v
	p.mu.Unlock()
}

// Enabled reports whether cue playback is enabled.
func (p *SoundCuePlayer) Enabled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.enabled
}

// Play triggers the cue asynchronously; playback failures never block recording.
func (p *SoundCuePlayer) Play(ev SoundEvent) {
	p.mu.Lock()
	if !p.enabled {
		p.mu.Unlock()
		return
	}
	snd := p.sounds[ev]
	p.mu.Unlock()
	if snd == nil {
		return
	}
	go func() {
		defer func() { _ = recover() }()
		snd.Play()
	}()
}

// synthesizeChime renders a smooth attack/decay sine tone as a mygo/audio.Sound.
func synthesizeChime(freqHz, durationSec, gain float64) *mygoaudio.Sound {
	const sr = 44100
	n := int(sr * durationSec)
	samples := make([]float32, n)
	for i := range n {
		t := float64(i) / float64(sr)
		env := 1.0
		if i < sr/200 {
			env = float64(i) / float64(sr/200)
		} else {
			env = math.Exp(-5.0 * t / durationSec)
		}
		samples[i] = float32(gain * env * math.Sin(2.0*math.Pi*freqHz*t))
	}
	return mygoaudio.NewSound(sr, 1, samples)
}
