package audio

import (
	"crypto/rand"
	"encoding/binary"
	"math"
	"math/cmplx"
	"strings"
	"sync"
)

const (
	// VoicePrivacyOff disables cloud voiceprint anonymization (raw audio passthrough).
	VoicePrivacyOff = "off"
	// VoicePrivacyStandard applies per-session randomized same-direction pitch + McAdams formant warping.
	// Recommended default: preserves cloud ASR accuracy while disrupting both F0 and formant voiceprint cues.
	VoicePrivacyStandard = "standard"
	// VoicePrivacyStrong applies stronger same-direction pitch + McAdams formant warping.
	VoicePrivacyStrong = "strong"
)

// NormalizeVoicePrivacyMode maps arbitrary config strings to a valid voice privacy mode.
func NormalizeVoicePrivacyMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case VoicePrivacyOff, "none", "false", "disabled":
		return VoicePrivacyOff
	case VoicePrivacyStrong, "high", "max":
		return VoicePrivacyStrong
	case VoicePrivacyStandard, "default", "mcadams", "mcadams_random", "on", "true", "":
		return VoicePrivacyStandard
	default:
		return VoicePrivacyStandard
	}
}

func cryptoRandFloat64() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	v := binary.LittleEndian.Uint64(b[:]) >> 11
	return float64(v) / (1 << 53)
}

func sampleSameDirectionParams(mode string) (semitones float64, alpha float64) {
	norm := NormalizeVoicePrivacyMode(mode)
	if norm == VoicePrivacyOff {
		return 0, 1.0
	}
	// 50% same-direction UP (pitch up + alpha < 1 shifts F1/F2 up),
	// 50% same-direction DOWN (pitch down + alpha > 1 shifts F1/F2 down).
	// Same-direction pairing prevents pitch and McAdams shifts from cancelling each other.
	up := cryptoRandFloat64() < 0.5
	u1 := cryptoRandFloat64()
	u2 := cryptoRandFloat64()
	if norm == VoicePrivacyStrong {
		if up {
			return 2.5 + u1*0.7, 0.76 + u2*0.06 // [+2.5..+3.2 st], [0.76..0.82]
		}
		return -(2.5 + u1*0.7), 1.15 + u2*0.05 // [-2.5..-3.2 st], [1.15..1.20]
	}
	// Standard (recommended balanced sweet spot)
	if up {
		return 1.5 + u1*1.0, 0.80 + u2*0.06 // [+1.5..+2.5 st], [0.80..0.86]
	}
	return -(1.5 + u1*1.0), 1.12 + u2*0.04 // [-1.5..-2.5 st], [1.12..1.16]
}

// VoiceAnonymizer is a pure-Go, zero-CGO streaming 3-stage voiceprint anonymizer
// operating on 16 kHz mono PCM16 frames (320 samples / 20 ms):
//
//	Stage 0: 80 Hz 1st-order high-pass filter (removes DC offset & low-frequency rumble)
//	Stage 1: Streaming WSOLA pitch shift (shifts F0 register while preserving relative tones & duration)
//	Stage 2: Energy-gated 20-order LPC McAdams pole-angle warping (non-linearly warps vocal tract formants)
type VoiceAnonymizer struct {
	mu        sync.Mutex
	mode      string
	semitones float64
	alpha     float64

	// Stage 0: 80 Hz high-pass state
	hpPrevIn  float64
	hpPrevOut float64

	// Stage 1: Streaming WSOLA pitch-shift state
	pitchRatio   float64
	wsWin        [320]float64
	wsInBuf      []float64
	wsAnaCursor  float64
	wsPrevAnaRel int
	wsHasPrev    bool
	wsOLATail    [160]float64
	wsOLANorm    [160]float64
	wsStretched  []float64
	wsResampPos  float64

	// Stage 2: Streaming McAdams 50% Hann OLA state
	mcWin      [320]float64
	mcPrevHalf [160]float64
	mcOLATail  [160]float64
	mcOLANorm  [160]float64
	mcPrimed   bool
}

// NewVoiceAnonymizer creates a streaming VoiceAnonymizer with randomized same-direction
// parameters sampled for the requested mode (off | standard | strong).
// Returns nil when mode resolves to VoicePrivacyOff.
func NewVoiceAnonymizer(mode string) *VoiceAnonymizer {
	norm := NormalizeVoicePrivacyMode(mode)
	if norm == VoicePrivacyOff {
		return nil
	}
	semi, alpha := sampleSameDirectionParams(norm)
	a := NewVoiceAnonymizerWithParams(semi, alpha)
	a.mode = norm
	return a
}

// NewVoiceAnonymizerWithParams creates a deterministic VoiceAnonymizer with explicit
// pitch shift (in semitones) and McAdams coefficient (alpha).
func NewVoiceAnonymizerWithParams(semitones, alpha float64) *VoiceAnonymizer {
	if semitones > 6.0 {
		semitones = 6.0
	} else if semitones < -6.0 {
		semitones = -6.0
	}
	if alpha <= 0 {
		alpha = 1.0
	} else if alpha < 0.55 {
		alpha = 0.55
	} else if alpha > 1.45 {
		alpha = 1.45
	}
	a := &VoiceAnonymizer{
		mode:       VoicePrivacyStandard,
		semitones:  semitones,
		alpha:      alpha,
		pitchRatio: math.Pow(2.0, semitones/12.0),
		wsInBuf:    make([]float64, 0, 1024),
	}
	for i := 0; i < 320; i++ {
		w := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/320.0))
		a.wsWin[i] = w
		a.mcWin[i] = w
	}
	return a
}

// Params returns the active (semitones, alpha) pair for this session.
func (a *VoiceAnonymizer) Params() (semitones, alpha float64) {
	if a == nil {
		return 0, 1.0
	}
	return a.semitones, a.alpha
}

// Mode returns the configured mode ("standard", "strong", or "off").
func (a *VoiceAnonymizer) Mode() string {
	if a == nil {
		return VoicePrivacyOff
	}
	return a.mode
}

// ProcessFrame anonymizes one 16 kHz mono PCM16 frame (typically 320 samples / 20 ms)
// and returns a newly allocated PCM16 slice of identical length.
func (a *VoiceAnonymizer) ProcessFrame(pcm []int16) []int16 {
	if a == nil || len(pcm) == 0 {
		cp := make([]int16, len(pcm))
		copy(cp, pcm)
		return cp
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	n := len(pcm)
	buf := make([]float64, n)
	const hpAlpha = 0.9690 // 80 Hz high-pass @ 16 kHz
	for i, s := range pcm {
		x := float64(s) / 32768.0
		y := hpAlpha * (a.hpPrevOut + x - a.hpPrevIn)
		a.hpPrevIn = x
		a.hpPrevOut = y
		buf[i] = y
	}

	if math.Abs(a.semitones) >= 1e-3 {
		buf = a.processPitchShiftLocked(buf)
	}
	if math.Abs(a.alpha-1.0) >= 1e-3 && n == FrameSamples {
		buf = a.processMcAdams320Locked(buf)
	}

	out := make([]int16, n)
	for i, v := range buf {
		if v > 1.0 {
			v = 1.0
		} else if v < -1.0 {
			v = -1.0
		}
		out[i] = int16(math.Round(v * 32767.0))
	}
	return out
}

// processPitchShiftLocked performs streaming WSOLA time-scale modification followed by
// linear resampling to emit exact len(in) samples per call.
func (a *VoiceAnonymizer) processPitchShiftLocked(in []float64) []float64 {
	const (
		winSize = 320
		synHop  = 160
		tol     = 48
	)
	n := len(in)
	a.wsInBuf = append(a.wsInBuf, in...)
	anaHop := float64(synHop) / a.pitchRatio

	// Produce WSOLA stretched hops as long as we have enough lookahead in wsInBuf.
	for {
		target := int(math.Round(a.wsAnaCursor))
		if target+winSize+tol > len(a.wsInBuf) {
			break
		}
		best := target
		if a.wsHasPrev {
			nat := a.wsPrevAnaRel + synHop
			if nat >= 0 && nat+synHop <= len(a.wsInBuf) {
				lo := target - tol
				if lo < 0 {
					lo = 0
				}
				hi := target + tol
				if hi+winSize > len(a.wsInBuf) {
					hi = len(a.wsInBuf) - winSize
				}
				bestScore := -1e30
				for cand := lo; cand <= hi; cand += 2 {
					var dot, e1, e2 float64
					for k := 0; k < synHop; k += 2 {
						va := a.wsInBuf[nat+k]
						vb := a.wsInBuf[cand+k]
						dot += va * vb
						e1 += va * va
						e2 += vb * vb
					}
					score := dot / (math.Sqrt(e1*e2) + 1e-10)
					if score > bestScore {
						bestScore = score
						best = cand
					}
				}
			}
		}

		// Overlap-add first 160 samples with previous tail -> emit 160 stretched samples
		for i := 0; i < synHop; i++ {
			num := a.wsOLATail[i] + a.wsInBuf[best+i]*a.wsWin[i]
			den := a.wsOLANorm[i] + a.wsWin[i]
			if den > 1e-4 {
				num /= den
			}
			a.wsStretched = append(a.wsStretched, num)
		}
		// Save second 160 samples as new OLA tail
		for i := 0; i < synHop; i++ {
			a.wsOLATail[i] = a.wsInBuf[best+synHop+i] * a.wsWin[synHop+i]
			a.wsOLANorm[i] = a.wsWin[synHop+i]
		}
		a.wsPrevAnaRel = best
		a.wsHasPrev = true
		a.wsAnaCursor += anaHop

		// Compact consumed prefix of wsInBuf
		minKeep := int(math.Floor(a.wsAnaCursor)) - tol - synHop
		if a.wsPrevAnaRel < minKeep {
			minKeep = a.wsPrevAnaRel
		}
		if minKeep > 256 {
			copy(a.wsInBuf, a.wsInBuf[minKeep:])
			a.wsInBuf = a.wsInBuf[:len(a.wsInBuf)-minKeep]
			a.wsAnaCursor -= float64(minKeep)
			a.wsPrevAnaRel -= minKeep
		}
	}

	// Resample stretched stream back to exact n samples (zero-pad only during initial ~10ms fill).
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		idx := int(a.wsResampPos)
		frac := a.wsResampPos - float64(idx)
		if idx+1 < len(a.wsStretched) {
			out[i] = a.wsStretched[idx]*(1.0-frac) + a.wsStretched[idx+1]*frac
			a.wsResampPos += a.pitchRatio
		} else {
			break
		}
	}
	drop := int(a.wsResampPos)
	if drop > 0 {
		if drop >= len(a.wsStretched) {
			a.wsStretched = a.wsStretched[:0]
			a.wsResampPos = 0
		} else {
			copy(a.wsStretched, a.wsStretched[drop:])
			a.wsStretched = a.wsStretched[:len(a.wsStretched)-drop]
			a.wsResampPos -= float64(drop)
		}
	}
	return out
}

// processMcAdams320Locked processes one 320-sample frame as two 50%-overlapping
// 320-sample Hann-windowed sub-frames (hop = 160 samples = 10 ms).
func (a *VoiceAnonymizer) processMcAdams320Locked(in []float64) []float64 {
	const (
		frameSize = 320
		hopSize   = 160
	)
	out := make([]float64, frameSize)

	var subA [frameSize]float64
	if a.mcPrimed {
		copy(subA[:hopSize], a.mcPrevHalf[:])
	}
	copy(subA[hopSize:], in[:hopSize])
	synA := a.mcAdamsSingleFrame(subA[:])
	for i := 0; i < hopSize; i++ {
		num := a.mcOLATail[i] + synA[i]
		den := a.mcOLANorm[i] + a.mcWin[i]
		if den > 1e-4 {
			num /= den
		}
		out[i] = num
	}
	for i := 0; i < hopSize; i++ {
		a.mcOLATail[i] = synA[hopSize+i]
		a.mcOLANorm[i] = a.mcWin[hopSize+i]
	}

	synB := a.mcAdamsSingleFrame(in)
	for i := 0; i < hopSize; i++ {
		num := a.mcOLATail[i] + synB[i]
		den := a.mcOLANorm[i] + a.mcWin[i]
		if den > 1e-4 {
			num /= den
		}
		out[hopSize+i] = num
	}
	for i := 0; i < hopSize; i++ {
		a.mcOLATail[i] = synB[hopSize+i]
		a.mcOLANorm[i] = a.mcWin[hopSize+i]
	}

	copy(a.mcPrevHalf[:], in[hopSize:])
	a.mcPrimed = true
	return out
}

func (a *VoiceAnonymizer) mcAdamsSingleFrame(raw []float64) [320]float64 {
	const (
		frameSize = 320
		order     = 20
	)
	var frame [frameSize]float64
	var energy float64
	for i := 0; i < frameSize; i++ {
		v := raw[i] * a.mcWin[i]
		frame[i] = v
		energy += v * v
	}
	// Noise-aware energy gate: pass quiet/silence frames untouched to avoid amplifying hiss.
	if energy/float64(frameSize) < 1e-5 {
		return frame
	}

	var r [order + 1]float64
	for k := 0; k <= order; k++ {
		var s float64
		for i := k; i < frameSize; i++ {
			s += frame[i] * frame[i-k]
		}
		r[k] = s
	}
	r[0] *= 1.0002 // diagonal loading for stability

	lpc, ok := lpcLevinsonDurbin(r[:], order)
	if !ok {
		return frame
	}

	var res [frameSize]float64
	for i := 0; i < frameSize; i++ {
		s := frame[i]
		for k := 1; k <= order && i-k >= 0; k++ {
			s += lpc[k] * frame[i-k]
		}
		res[i] = s
	}

	poles := lpcPolyRoots(lpc)
	for i, z := range poles {
		rad := cmplx.Abs(z)
		if rad > 0.990 {
			rad = 0.990
		}
		if math.Abs(imag(z)) > 1e-5 {
			ang := cmplx.Phase(z)
			newAbs := math.Pow(math.Abs(ang), a.alpha)
			if newAbs < 0.02 {
				newAbs = 0.02
			}
			if newAbs > math.Pi-0.02 {
				newAbs = math.Pi - 0.02
			}
			if ang < 0 {
				newAbs = -newAbs
			}
			poles[i] = cmplx.Rect(rad, newAbs)
		} else {
			poles[i] = complex(math.Copysign(rad, real(z)), 0)
		}
	}
	lpcNew := lpcRootsToPoly(poles)

	var syn [frameSize]float64
	var synEnergy float64
	for i := 0; i < frameSize; i++ {
		s := res[i]
		for k := 1; k <= order && i-k >= 0; k++ {
			s -= lpcNew[k] * syn[i-k]
		}
		if math.IsNaN(s) || math.IsInf(s, 0) || math.Abs(s) > 10.0 {
			s = frame[i]
		}
		syn[i] = s
		synEnergy += s * s
	}
	gain := 1.0
	if synEnergy > 1e-10 {
		gain = math.Sqrt(energy / synEnergy)
		if gain > 2.5 {
			gain = 2.5
		}
	}
	for i := 0; i < frameSize; i++ {
		syn[i] *= gain
	}
	return syn
}

func lpcLevinsonDurbin(r []float64, p int) ([]float64, bool) {
	if r[0] <= 1e-10 {
		return nil, false
	}
	a := make([]float64, p+1)
	prev := make([]float64, p+1)
	a[0] = 1.0
	err := r[0]
	for m := 1; m <= p; m++ {
		acc := r[m]
		for j := 1; j < m; j++ {
			acc += a[j] * r[m-j]
		}
		k := -acc / err
		if math.Abs(k) >= 0.9999 {
			return nil, false
		}
		copy(prev, a)
		for j := 1; j < m; j++ {
			a[j] = prev[j] + k*prev[m-j]
		}
		a[m] = k
		err *= (1.0 - k*k)
		if err <= 1e-12 {
			return nil, false
		}
	}
	return a, true
}

func lpcPolyRoots(a []float64) []complex128 {
	p := len(a) - 1
	roots := make([]complex128, p)
	for k := 0; k < p; k++ {
		ang := 2.0*math.Pi*float64(k)/float64(p) + 0.13
		roots[k] = cmplx.Rect(0.85, ang)
	}
	for iter := 0; iter < 30; iter++ {
		maxStep := 0.0
		for i := 0; i < p; i++ {
			z := roots[i]
			pz := complex(a[0], 0)
			dpz := complex(0, 0)
			for k := 1; k <= p; k++ {
				dpz = dpz*z + pz
				pz = pz*z + complex(a[k], 0)
			}
			if cmplx.Abs(pz) < 1e-13 {
				continue
			}
			newton := pz / dpz
			sum := complex(0, 0)
			for j := 0; j < p; j++ {
				if j == i {
					continue
				}
				diff := z - roots[j]
				if cmplx.Abs(diff) > 1e-14 {
					sum += 1.0 / diff
				}
			}
			denom := 1.0 - newton*sum
			if cmplx.Abs(denom) < 1e-14 {
				continue
			}
			w := newton / denom
			roots[i] -= w
			if step := cmplx.Abs(w); step > maxStep {
				maxStep = step
			}
		}
		if maxStep < 1e-10 {
			break
		}
	}
	return roots
}

func lpcRootsToPoly(roots []complex128) []float64 {
	p := len(roots)
	c := make([]complex128, p+1)
	c[0] = 1
	for _, r := range roots {
		for k := p; k >= 1; k-- {
			c[k] -= r * c[k-1]
		}
	}
	out := make([]float64, p+1)
	for i := range c {
		out[i] = real(c[i])
	}
	return out
}
