package vkplugin

import (
	"math"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
)

// VoicePrivacyAudioPlugin wraps internal/dsp.VoiceAnonymizer as a composable AudioPlugin.
// When Mode is "off", NewProcessor returns a no-op passthrough processor.
// It marks SkipForOffline() == true so local offline providers receive raw PCM untouched.
type VoicePrivacyAudioPlugin struct {
	Mode       string
	Fixed      bool
	Semitones  float64
	Alpha      float64
	ApplyToAll bool // If true, also applies even to offline providers (default false)
}

func (p *VoicePrivacyAudioPlugin) ID() string {
	return "audio.voice_privacy"
}

func (p *VoicePrivacyAudioPlugin) SkipForOffline() bool {
	return !p.ApplyToAll
}

func (p *VoicePrivacyAudioPlugin) NewProcessor() AudioProcessor {
	if p.Fixed {
		return &voicePrivacyProc{
			fixed:     true,
			semitones: p.Semitones,
			alpha:     p.Alpha,
			anon:      dsp.NewVoiceAnonymizerWithParams(p.Semitones, p.Alpha),
		}
	}
	mode := dsp.NormalizeVoicePrivacyMode(p.Mode)
	return &voicePrivacyProc{
		mode: mode,
		anon: dsp.NewVoiceAnonymizer(mode),
	}
}

type voicePrivacyProc struct {
	mode      string
	fixed     bool
	semitones float64
	alpha     float64
	anon      *dsp.VoiceAnonymizer
}

func (v *voicePrivacyProc) Process(pcm []int16) []int16 {
	if v.anon == nil || len(pcm) == 0 {
		return pcm
	}
	return v.anon.ProcessFrame(pcm)
}

func (v *voicePrivacyProc) Reset() {
	if v.fixed {
		v.anon = dsp.NewVoiceAnonymizerWithParams(v.semitones, v.alpha)
		return
	}
	v.anon = dsp.NewVoiceAnonymizer(v.mode)
}

// LeadSilenceAudioPlugin prepends N milliseconds of digital silence before the
// first non-empty frame of each session (mitigating Bluetooth HFP/SCO startup clipping
// and cloud ASR cold-start truncation).
type LeadSilenceAudioPlugin struct {
	Millis int
}

func (p *LeadSilenceAudioPlugin) ID() string {
	return "audio.lead_silence"
}

func (p *LeadSilenceAudioPlugin) SkipForOffline() bool { return false }

func (p *LeadSilenceAudioPlugin) NewProcessor() AudioProcessor {
	ms := p.Millis
	if ms < 0 {
		ms = 0
	}
	if ms > 1000 {
		ms = 1000
	}
	return &leadSilenceProc{samples: ms * dsp.SampleRate / 1000}
}

type leadSilenceProc struct {
	samples int
	emitted bool
}

func (l *leadSilenceProc) Process(pcm []int16) []int16 {
	if l.emitted || l.samples <= 0 || len(pcm) == 0 {
		return pcm
	}
	l.emitted = true
	out := make([]int16, l.samples+len(pcm))
	copy(out[l.samples:], pcm)
	return out
}

func (l *leadSilenceProc) Reset() {
	l.emitted = false
}

// GainAudioPlugin applies fixed dB gain with hard clipping to PCM16 audio.
type GainAudioPlugin struct {
	GainDB float64
}

func (p *GainAudioPlugin) ID() string {
	return "audio.gain"
}

func (p *GainAudioPlugin) SkipForOffline() bool { return false }

func (p *GainAudioPlugin) NewProcessor() AudioProcessor {
	mult := 1.0
	if p.GainDB != 0 {
		mult = math.Pow(10.0, p.GainDB/20.0)
	}
	return &gainProc{mult: mult}
}

type gainProc struct {
	mult float64
}

func (g *gainProc) Process(pcm []int16) []int16 {
	if g.mult == 1.0 || len(pcm) == 0 {
		return pcm
	}
	out := make([]int16, len(pcm))
	for i, s := range pcm {
		v := math.Round(float64(s) * g.mult)
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		out[i] = int16(v)
	}
	return out
}

func (g *gainProc) Reset() {}

// ChainAudioPlugin composes multiple AudioPlugins into a single AudioPlugin (插件套插件).
type ChainAudioPlugin struct {
	Name    string
	Plugins []AudioPlugin
}

func (c *ChainAudioPlugin) ID() string {
	if c.Name != "" {
		return c.Name
	}
	return "audio.chain"
}

func (c *ChainAudioPlugin) SkipForOffline() bool {
	if len(c.Plugins) == 0 {
		return false
	}
	for _, p := range c.Plugins {
		if p != nil && !p.SkipForOffline() {
			return false
		}
	}
	return true
}

func (c *ChainAudioPlugin) NewProcessor() AudioProcessor {
	procs := make([]AudioProcessor, 0, len(c.Plugins))
	for _, p := range c.Plugins {
		if p != nil {
			procs = append(procs, p.NewProcessor())
		}
	}
	return &chainAudioProc{procs: procs}
}

type chainAudioProc struct {
	procs []AudioProcessor
}

func (c *chainAudioProc) Process(pcm []int16) []int16 {
	cur := pcm
	for _, p := range c.procs {
		cur = p.Process(cur)
	}
	return cur
}

func (c *chainAudioProc) Reset() {
	for _, p := range c.procs {
		p.Reset()
	}
}
