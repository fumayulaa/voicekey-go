// Package audio provides zero-CGO 16 kHz mono PCM16 microphone capture,
// preroll ring buffering, lead silence pacing, RMS dBFS speech metering,
// deterministic fake capture for tests, and WAV sound cue playback.
package audio

import (
	"context"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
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
	// PrerollFrames holds 1 second (50 × 20 ms) of pre-activation audio.
	PrerollFrames = 50
	// LeadZeroFrames is 200 ms (10 × 20 ms) of leading silence prepended for ASRs.
	LeadZeroFrames = 10
	// SpeechLevelThreshold matches VoiceKey's normalized speech trigger threshold.
	SpeechLevelThreshold float32 = 0.3
	// FloorDBFS is mapped to normalized level 0.0.
	FloorDBFS = -50.0
	// CeilDBFS is mapped to normalized level 1.0.
	CeilDBFS = -10.0
)

// DeviceInfo describes an available microphone device.
type DeviceInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Channels   int    `json:"channels"`
	SampleRate int    `json:"sample_rate"`
	IsDefault  bool   `json:"is_default"`
}

// ListMicrophones enumerates microphone input devices using mygo's zero-CGO audiocapture plugin.
func ListMicrophones() ([]DeviceInfo, error) {
	devs, err := audiocapture.Devices()
	if err != nil {
		return nil, err
	}
	out := make([]DeviceInfo, 0, len(devs))
	for _, d := range devs {
		if d.Kind != audiocapture.KindMicrophone {
			continue
		}
		out = append(out, DeviceInfo{
			ID:         d.ID,
			Name:       d.Name,
			Channels:   d.Channels,
			SampleRate: d.SampleRate,
			IsDefault:  d.IsDefault,
		})
	}
	return out, nil
}


// IsVirtualLoopbackName reports whether a microphone display name looks like a virtual audio cable
// or loopback sink (e.g. VB-Audio CABLE Output, Stereo Mix, BlackHole) that outputs digital silence
// when no application is actively routing audio into it.
func IsVirtualLoopbackName(name string) bool {
	lower := strings.ToLower(name)
	for _, kw := range []string{"cable output", "vb-audio", "vb-cable", "voicemeeter", "stereo mix", "立体声混音", "blackhole", "soundflower", "loopback", "pico virtual", "virtual desktop", "crossdesk"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// ResolveMicrophone matches preferred against available microphones by exact ID, exact Name
// (case-insensitive, for backward compatibility with original Rust VoiceKey settings.json),
// or substring Name match.

// SelectSmartDefaultMicrophone returns a real non-loopback microphone when the OS
// default microphone is a virtual loopback cable (such as VB-Audio CABLE Output on Windows),
// preventing out-of-the-box -100 dBFS silent recordings when settings.json has mic="".
func SelectSmartDefaultMicrophone() (DeviceInfo, bool) {
	devs, err := ListMicrophones()
	if err != nil || len(devs) == 0 {
		return DeviceInfo{}, false
	}
	for _, d := range devs {
		if d.IsDefault && !IsVirtualLoopbackName(d.Name) {
			return DeviceInfo{}, false
		}
	}
	for _, d := range devs {
		if !IsVirtualLoopbackName(d.Name) && d.Channels > 0 {
			return d, true
		}
	}
	for _, d := range devs {
		if !IsVirtualLoopbackName(d.Name) {
			return d, true
		}
	}
	return DeviceInfo{}, false
}

func ResolveMicrophone(preferred string) (DeviceInfo, bool) {
	preferred = strings.TrimSpace(preferred)
	if preferred == "" || strings.EqualFold(preferred, "default") {
		return DeviceInfo{}, false
	}
	devs, err := ListMicrophones()
	if err != nil {
		return DeviceInfo{}, false
	}
	for _, d := range devs {
		if d.ID == preferred {
			return d, true
		}
	}
	for _, d := range devs {
		if strings.EqualFold(d.Name, preferred) {
			return d, true
		}
	}
	lower := strings.ToLower(preferred)
	for _, d := range devs {
		if strings.Contains(strings.ToLower(d.Name), lower) {
			return d, true
		}
	}
	return DeviceInfo{}, false
}

// Capture streams 320-sample (20 ms) 16 kHz mono PCM16 frames and normalized level readings.
// Calling Start while already running atomically replaces the active frame sink and binds the
// stream lifetime to the new ctx (enabling zero-drop prewarm -> live transitions).
type Capture interface {
	Start(ctx context.Context, onFrame func(pcm []int16, level float32)) error
	Stop() error
}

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

// PrerollRing is a fixed-capacity ring buffer storing the most recent PrerollFrames
// PCM16 frames (1 second at 20 ms/frame).
type PrerollRing struct {
	mu     sync.Mutex
	buf    [][]int16
	cap    int
	head   int
	length int
}

// NewPrerollRing creates a ring buffer holding up to capacity frames.
func NewPrerollRing(capacity int) *PrerollRing {
	if capacity <= 0 {
		capacity = PrerollFrames
	}
	return &PrerollRing{
		buf: make([][]int16, capacity),
		cap: capacity,
	}
}

// Push appends a copy of frame, overwriting the oldest frame when full.
func (r *PrerollRing) Push(frame []int16) {
	cp := make([]int16, len(frame))
	copy(cp, frame)
	r.mu.Lock()
	idx := (r.head + r.length) % r.cap
	if r.length == r.cap {
		r.buf[r.head] = cp
		r.head = (r.head + 1) % r.cap
	} else {
		r.buf[idx] = cp
		r.length++
	}
	r.mu.Unlock()
}

// Drain removes and returns all buffered frames in chronological order.
func (r *PrerollRing) Drain() [][]int16 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.length == 0 {
		return nil
	}
	out := make([][]int16, r.length)
	for i := range r.length {
		out[i] = r.buf[(r.head+i)%r.cap]
		r.buf[(r.head+i)%r.cap] = nil
	}
	r.head = 0
	r.length = 0
	return out
}

// Len returns the current number of buffered frames.
func (r *PrerollRing) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.length
}

// LeadPacer prepends LeadZeroFrames (10 × 20 ms = 200 ms) of silence at a pace
// of at least FrameDuration per frame before emitting live audio frames.
type LeadPacer struct {
	leadFrames int
	pace       time.Duration
	sleepFn    func(time.Duration)
	sent       bool
	mu         sync.Mutex
}

// NewLeadPacer constructs a LeadPacer with default 10 zero frames at 20 ms pace.
func NewLeadPacer(leadFrames int, pace time.Duration) *LeadPacer {
	if leadFrames <= 0 {
		leadFrames = LeadZeroFrames
	}
	if pace < 0 {
		pace = FrameDuration
	}
	return &LeadPacer{
		leadFrames: leadFrames,
		pace:       pace,
		sleepFn:    time.Sleep,
	}
}

// SetSleep overrides the sleep function for deterministic unit tests.
func (p *LeadPacer) SetSleep(fn func(time.Duration)) {
	p.mu.Lock()
	p.sleepFn = fn
	p.mu.Unlock()
}

// SendLead emits the leading zero frames once if not already sent.
func (p *LeadPacer) SendLead(ctx context.Context, emit func([]int16) error) error {
	p.mu.Lock()
	if p.sent {
		p.mu.Unlock()
		return nil
	}
	p.sent = true
	lead := p.leadFrames
	pace := p.pace
	sleep := p.sleepFn
	p.mu.Unlock()

	zero := make([]int16, FrameSamples)
	for i := range lead {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := emit(zero); err != nil {
			return err
		}
		if i+1 < lead && pace > 0 && sleep != nil {
			sleep(pace)
		}
	}
	return nil
}

// Reset allows the pacer to emit leading silence again on a new session.
func (p *LeadPacer) Reset() {
	p.mu.Lock()
	p.sent = false
	p.mu.Unlock()
}

// MyGoCapture wraps github.com/egoist/mygo/plugins/audiocapture with PresetSpeech,
// exact 320-sample (20 ms) frame slicing, and automatic default-microphone fallback
// when a configured DeviceID is unplugged or unavailable.
type MyGoCapture struct {
	DeviceID string
	Backend  audiocapture.Backend // optional override for testing

	mu           sync.Mutex
	rec          *audiocapture.Recorder
	running      bool
	activeDevice string
	fallbackUsed bool
	sink         func(pcm []int16, level float32)
	watchGen      uint64
	watchCancel   context.CancelFunc
	workerStop    chan struct{}
	droppedFrames atomic.Uint64
}

// DroppedFrames returns the cumulative count of PCM frames dropped due to backpressure.
func (c *MyGoCapture) DroppedFrames() uint64 {
	return c.droppedFrames.Load()
}

// NewMyGoCapture constructs a microphone Capture using mygo's audiocapture plugin.
func NewMyGoCapture(deviceID string) *MyGoCapture {
	return &MyGoCapture{DeviceID: deviceID}
}

// SetDeviceID updates the preferred microphone device ID for subsequent opens.
func (c *MyGoCapture) SetDeviceID(deviceID string) {
	c.mu.Lock()
	c.DeviceID = deviceID
	c.mu.Unlock()
}

// ActiveDeviceID returns the device ID used by the current or most recent open.
func (c *MyGoCapture) ActiveDeviceID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeDevice
}

// FallbackUsed reports whether the last Start fell back to the default microphone.
func (c *MyGoCapture) FallbackUsed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fallbackUsed
}

// Start opens and starts the microphone stream, emitting exact 320-sample frames.
// If the stream is already running (e.g. from Prewarm), Start atomically replaces
// the active frame sink and context watcher without reopening or dropping audio.
// If a specific DeviceID was configured and fails to open/start, Start automatically
// falls back once to the system default microphone (DeviceID="").
func (c *MyGoCapture) Start(ctx context.Context, onFrame func(pcm []int16, level float32)) error {
	c.mu.Lock()
	if c.running {
		c.sink = onFrame
		c.armContextWatcherLocked(ctx)
		c.mu.Unlock()
		return nil
	}

	c.sink = onFrame
	preferredID := strings.TrimSpace(c.DeviceID)
	explicit := preferredID != "" && !strings.EqualFold(preferredID, "default")
	if !explicit {
		preferredID = ""
		if c.Backend == nil {
			if smart, ok := SelectSmartDefaultMicrophone(); ok {
				preferredID = smart.ID
			}
		}
	} else if c.Backend == nil {
		if resolved, ok := ResolveMicrophone(preferredID); ok {
			preferredID = resolved.ID
		}
	}
	backend := c.Backend

	type asyncFrame struct {
		pcm   []int16
		level float32
	}
	openAndStart := func(devID string) (*audiocapture.Recorder, chan asyncFrame, error) {
		var sliceMu sync.Mutex
		pending := make([]int16, 0, FrameSamples*2)
		var scratch []int16
		frameCh := make(chan asyncFrame, 256)

		rec, err := audiocapture.Open(audiocapture.Options{
			DeviceID:      devID,
			Backend:       backend,
			Format:        audiocapture.PresetSpeech,
			FrameDuration: FrameDuration,
			OnSamples: func(samples []float32, _ audiocapture.FrameInfo) {
				sliceMu.Lock()
				scratch = Float32ToPCM16(samples, scratch)
				pending = append(pending, scratch...)
				for len(pending) >= FrameSamples {
					frame := make([]int16, FrameSamples)
					copy(frame, pending[:FrameSamples])
					remaining := copy(pending, pending[FrameSamples:])
					pending = pending[:remaining]
					level, _ := ComputeLevelDBFS(frame)
					select {
					case frameCh <- asyncFrame{pcm: frame, level: level}:
					default:
						c.droppedFrames.Add(1)
					}
				}
				sliceMu.Unlock()
			},
		})
		if err != nil {
			return nil, nil, err
		}
		if err := rec.Start(); err != nil {
			_ = rec.Close()
			return nil, nil, err
		}
		return rec, frameCh, nil
	}

	rec, frameCh, err := openAndStart(preferredID)
	usedFallback := false
	activeDev := preferredID
	if err != nil && preferredID != "" {
		if fbRec, fbCh, fbErr := openAndStart(""); fbErr == nil {
			rec = fbRec
			frameCh = fbCh
			err = nil
			usedFallback = true
			activeDev = ""
		}
	}
	if err != nil {
		c.sink = nil
		c.mu.Unlock()
		return err
	}

	stopWorker := make(chan struct{})
	c.workerStop = stopWorker
	go func() {
		for {
			select {
			case <-stopWorker:
				return
			case af := <-frameCh:
				c.mu.Lock()
				cb := c.sink
				running := c.running
				c.mu.Unlock()
				if running && cb != nil {
					cb(af.pcm, af.level)
				}
			}
		}
	}()

	c.rec = rec
	c.running = true
	c.activeDevice = activeDev
	c.fallbackUsed = usedFallback
	c.armContextWatcherLocked(ctx)
	c.mu.Unlock()
	return nil
}

func (c *MyGoCapture) armContextWatcherLocked(ctx context.Context) {
	if c.watchCancel != nil {
		c.watchCancel()
		c.watchCancel = nil
	}
	c.watchGen++
	gen := c.watchGen
	if ctx == nil {
		return
	}
	wCtx, wCancel := context.WithCancel(context.Background())
	c.watchCancel = wCancel
	go func() {
		select {
		case <-wCtx.Done():
			return
		case <-ctx.Done():
			c.stopIfGen(gen)
		}
	}()
}

func (c *MyGoCapture) stopIfGen(gen uint64) {
	c.mu.Lock()
	if !c.running || c.watchGen != gen {
		c.mu.Unlock()
		return
	}
	rec := c.rec
	c.rec = nil
	c.running = false
	c.sink = nil
	if c.workerStop != nil {
		close(c.workerStop)
		c.workerStop = nil
	}
	if c.watchCancel != nil {
		c.watchCancel()
		c.watchCancel = nil
	}
	c.mu.Unlock()
	if rec != nil {
		_ = rec.Close()
	}
}

// Stop stops and closes the underlying audiocapture recorder.
func (c *MyGoCapture) Stop() error {
	c.mu.Lock()
	rec := c.rec
	c.rec = nil
	c.running = false
	c.sink = nil
	if c.workerStop != nil {
		close(c.workerStop)
		c.workerStop = nil
	}
	c.watchGen++
	if c.watchCancel != nil {
		c.watchCancel()
		c.watchCancel = nil
	}
	c.mu.Unlock()
	if rec != nil {
		return rec.Close()
	}
	return nil
}

// FakeCapture is a deterministic in-memory Capture for unit tests.
type FakeCapture struct {
	mu      sync.Mutex
	onFrame func(pcm []int16, level float32)
	started bool
	stopped bool
}

// NewFakeCapture creates a FakeCapture.
func NewFakeCapture() *FakeCapture {
	return &FakeCapture{}
}

// Start registers or atomically replaces the frame callback.
func (f *FakeCapture) Start(_ context.Context, onFrame func(pcm []int16, level float32)) error {
	f.mu.Lock()
	f.onFrame = onFrame
	f.started = true
	f.stopped = false
	f.mu.Unlock()
	return nil
}

// Stop clears the frame callback and marks capture stopped.
func (f *FakeCapture) Stop() error {
	f.mu.Lock()
	f.started = false
	f.stopped = true
	f.onFrame = nil
	f.mu.Unlock()
	return nil
}

// PushFrame injects a PCM16 frame and computes its RMS dBFS level.
func (f *FakeCapture) PushFrame(pcm []int16) {
	f.mu.Lock()
	cb := f.onFrame
	f.mu.Unlock()
	if cb != nil {
		level, _ := ComputeLevelDBFS(pcm)
		cb(pcm, level)
	}
}

// PushLevel injects a silent frame paired with an explicit level (for fast state-machine tests).
func (f *FakeCapture) PushLevel(level float32) {
	f.mu.Lock()
	cb := f.onFrame
	f.mu.Unlock()
	if cb != nil {
		cb(make([]int16, FrameSamples), level)
	}
}

// IsRunning reports whether Start has been called without a matching Stop.
func (f *FakeCapture) IsRunning() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started && !f.stopped
}
