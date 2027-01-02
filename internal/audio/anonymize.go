package audio

import "github.com/fumayulaa/voicekey-go/internal/dsp"

const (
	// VoicePrivacyOff disables cloud voiceprint anonymization (raw audio passthrough).
	VoicePrivacyOff = dsp.VoicePrivacyOff
	// VoicePrivacyStandard applies per-session randomized same-direction pitch + McAdams formant warping.
	VoicePrivacyStandard = dsp.VoicePrivacyStandard
	// VoicePrivacyStrong applies stronger same-direction pitch + McAdams formant warping.
	VoicePrivacyStrong = dsp.VoicePrivacyStrong
)

// VoiceAnonymizer is re-exported from internal/dsp for backward compatibility.
type VoiceAnonymizer = dsp.VoiceAnonymizer

// NormalizeVoicePrivacyMode maps arbitrary config strings to a valid voice privacy mode.
func NormalizeVoicePrivacyMode(mode string) string {
	return dsp.NormalizeVoicePrivacyMode(mode)
}

// NewVoiceAnonymizer creates a streaming VoiceAnonymizer with randomized same-direction
// parameters sampled for the requested mode (off | standard | strong).
func NewVoiceAnonymizer(mode string) *VoiceAnonymizer {
	return dsp.NewVoiceAnonymizer(mode)
}

// NewVoiceAnonymizerWithParams creates a deterministic VoiceAnonymizer with explicit
// pitch shift (in semitones) and McAdams coefficient (alpha).
func NewVoiceAnonymizerWithParams(semitones, alpha float64) *VoiceAnonymizer {
	return dsp.NewVoiceAnonymizerWithParams(semitones, alpha)
}
