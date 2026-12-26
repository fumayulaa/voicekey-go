package platform

import (
	"math"
	"slices"
	"sync"
	"time"
)

const (
	// VolumeFadeFrame is the per-step interval during smoothstep volume transitions.
	VolumeFadeFrame = 20 * time.Millisecond
	// VolumeFadeMinMS is the minimum fade duration target (250 ms).
	VolumeFadeMinMS float32 = 250.0
	// VolumeFadeMaxMS is the maximum fade duration target (450 ms).
	VolumeFadeMaxMS float32 = 450.0
	// VolumeFadeMinRelTravel is the relative travel floor mapped to VolumeFadeMinMS.
	VolumeFadeMinRelTravel float32 = 0.10
	// VolumeFadeMaxRelTravel is the relative travel ceiling mapped to VolumeFadeMaxMS.
	VolumeFadeMaxRelTravel float32 = 0.90
	// VolumeMinFadeSteps is the minimum step count (14 * 20ms -> ~260ms after immediate first write).
	VolumeMinFadeSteps = 14
	// VolumeMaxFadeSteps is the maximum step count (23 * 20ms -> ~440ms, strictly under 450ms).
	VolumeMaxFadeSteps = 23
	// VolumeHoldPoll is the ownership polling interval while ducked.
	VolumeHoldPoll = 120 * time.Millisecond
	// VolumeEpsilon is the scalar comparison tolerance matching volume.rs.
	VolumeEpsilon float32 = 0.002
)

// OutputVolumeValue is one channel/element scalar in [0, 1].
type OutputVolumeValue struct {
	Element uint32
	Value   float32
}

// OutputVolumeSnapshot captures a device identity and its current scalar volume/mute state.
type OutputVolumeSnapshot struct {
	DeviceID string
	NativeID uint64
	HasMuted bool
	Muted    bool
	Values   []OutputVolumeValue
}

// Clone returns a deep copy of s.
func (s OutputVolumeSnapshot) Clone() OutputVolumeSnapshot {
	out := s
	out.Values = slices.Clone(s.Values)
	return out
}

// SameDevice reports whether s and other refer to the same physical/logical output device.
func (s OutputVolumeSnapshot) SameDevice(other OutputVolumeSnapshot) bool {
	return s.DeviceID == other.DeviceID && s.NativeID == other.NativeID
}

// Matches reports whether s and other represent the same device and volume within VolumeEpsilon.
func (s OutputVolumeSnapshot) Matches(other OutputVolumeSnapshot) bool {
	if !s.SameDevice(other) {
		return false
	}
	if s.HasMuted && other.HasMuted && s.Muted != other.Muted {
		return false
	}
	if len(s.Values) != len(other.Values) {
		return false
	}
	for i := range s.Values {
		if s.Values[i].Element != other.Values[i].Element {
			return false
		}
		if float32(math.Abs(float64(s.Values[i].Value-other.Values[i].Value))) > VolumeEpsilon {
			return false
		}
	}
	return true
}

func (s OutputVolumeSnapshot) scaled(fraction float32) OutputVolumeSnapshot {
	out := s.Clone()
	for i := range out.Values {
		out.Values[i].Value = clamp01(out.Values[i].Value * fraction)
	}
	return out
}

func (s OutputVolumeSnapshot) interpolate(target OutputVolumeSnapshot, progress float32) OutputVolumeSnapshot {
	out := s.Clone()
	for i := range out.Values {
		out.Values[i].Value += (target.Values[i].Value - out.Values[i].Value) * progress
	}
	return out
}

func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// VolumeBackend reads and compare-and-set writes system output volume snapshots.
type VolumeBackend interface {
	DefaultSnapshot() (OutputVolumeSnapshot, bool)
	Snapshot(device OutputVolumeSnapshot) (OutputVolumeSnapshot, bool)
	Write(desired, expected OutputVolumeSnapshot) (OutputVolumeSnapshot, bool)
}

type volumeLease struct {
	original OutputVolumeSnapshot
	applied  OutputVolumeSnapshot
}

type volumeTransition struct {
	start      OutputVolumeSnapshot
	target     OutputVolumeSnapshot
	step       int
	totalSteps int
}

type volumeAdvance uint8

const (
	advanceInProgress volumeAdvance = iota
	advanceFinished
	advanceFailed
)

// DuckState is the pure, testable state machine ported 1:1 from crates/platform/src/volume.rs.
type DuckState struct {
	Active      bool
	Yielded     bool
	DuckSettled bool
	Fraction    float32
	lease       *volumeLease
	transition  *volumeTransition
}

// NewDuckState creates a DuckState with initial retained volume fraction in [0, 1].
func NewDuckState(fraction float32) *DuckState {
	return &DuckState{Fraction: clamp01(fraction)}
}

// SetActive starts or stops ducking while preserving smooth reversal from current applied level.
func (d *DuckState) SetActive(active bool) {
	if d.Active == active {
		return
	}
	d.Active = active
	d.transition = nil
	d.DuckSettled = false
	if !active {
		d.Yielded = false
	}
}

// Configure updates active and retained fraction atomically.
func (d *DuckState) Configure(active bool, fraction float32) {
	fraction = clamp01(fraction)
	fractionChanged := float32(math.Abs(float64(d.Fraction-fraction))) > VolumeEpsilon
	activeChanged := d.Active != active
	d.Fraction = fraction

	if activeChanged {
		d.SetActive(active)
	} else if active && fractionChanged && !d.Yielded {
		d.transition = nil
		d.DuckSettled = false
	}
}

// Quiescent reports whether no active transition or polling is needed.
func (d *DuckState) Quiescent() bool {
	return d.lease == nil && (!d.Active || d.Yielded)
}

// NextWait returns the sleep duration until the next Tick.
func (d *DuckState) NextWait() time.Duration {
	if d.transition != nil {
		return VolumeFadeFrame
	}
	return VolumeHoldPoll
}

// Tick advances the ducking state machine by one frame or poll step.
func (d *DuckState) Tick(backend VolumeBackend) {
	if backend == nil {
		return
	}
	if d.Active {
		d.tickActive(backend)
	} else {
		d.tickRestore(backend)
	}
}

func (d *DuckState) tickActive(backend VolumeBackend) {
	if d.Yielded {
		return
	}
	def, ok := backend.DefaultSnapshot()
	if !ok {
		return
	}

	if d.lease != nil && !def.SameDevice(d.lease.original) {
		d.restoreImmediately(backend)
		d.lease = nil
		d.transition = nil
		d.DuckSettled = false
	}

	if d.lease == nil {
		hasAudible := false
		for _, v := range def.Values {
			if v.Value > VolumeEpsilon {
				hasAudible = true
				break
			}
		}
		if (def.HasMuted && def.Muted) || d.Fraction >= 1.0 || !hasAudible {
			d.Yielded = true
			return
		}
		d.lease = &volumeLease{
			original: def.Clone(),
			applied:  def.Clone(),
		}
		d.DuckSettled = false
	}

	cur, ok := backend.Snapshot(d.lease.original)
	if !ok {
		return
	}
	if !cur.Matches(d.lease.applied) {
		// User manually adjusted volume: yield control immediately for this session.
		d.lease = nil
		d.transition = nil
		d.Yielded = true
		d.DuckSettled = false
		return
	}

	if d.DuckSettled {
		return
	}
	target := d.lease.original.scaled(d.Fraction)
	if d.ensureTransition(target) {
		d.DuckSettled = true
		return
	}
	if d.advance(backend) == advanceFinished {
		d.DuckSettled = true
	}
}

func (d *DuckState) tickRestore(backend VolumeBackend) {
	if d.lease == nil {
		return
	}
	cur, ok := backend.Snapshot(d.lease.original)
	if !ok {
		d.lease = nil
		d.transition = nil
		d.DuckSettled = false
		return
	}
	if !cur.Matches(d.lease.applied) {
		// User took control while restoring; never overwrite their new volume.
		d.lease = nil
		d.transition = nil
		d.DuckSettled = false
		return
	}
	target := d.lease.original.Clone()
	if d.ensureTransition(target) {
		d.lease = nil
		return
	}
	if d.advance(backend) == advanceFinished {
		d.lease = nil
	}
}

func (d *DuckState) ensureTransition(target OutputVolumeSnapshot) bool {
	if d.transition != nil {
		return false
	}
	if d.lease == nil || d.lease.applied.Matches(target) {
		return true
	}
	d.transition = &volumeTransition{
		start:      d.lease.applied.Clone(),
		target:     target,
		step:       0,
		totalSteps: computeFadeSteps(d.lease.original, d.lease.applied, target),
	}
	return false
}

func (d *DuckState) advance(backend VolumeBackend) volumeAdvance {
	if d.transition == nil {
		return advanceFinished
	}
	if d.lease == nil {
		d.transition = nil
		return advanceFailed
	}
	d.transition.step++
	linear := float32(d.transition.step) / float32(d.transition.totalSteps)
	progress := linear * linear * (3.0 - 2.0*linear)
	if progress > 1.0 {
		progress = 1.0
	}
	desired := d.transition.start.interpolate(d.transition.target, progress)
	actual, ok := backend.Write(desired, d.lease.applied)
	if !ok {
		d.lease = nil
		d.transition = nil
		d.DuckSettled = false
		if d.Active {
			d.Yielded = true
		}
		return advanceFailed
	}
	d.lease.applied = actual.Clone()
	if d.transition.step >= d.transition.totalSteps {
		d.transition = nil
		return advanceFinished
	}
	return advanceInProgress
}

func (d *DuckState) restoreImmediately(backend VolumeBackend) {
	if d.lease == nil {
		return
	}
	cur, ok := backend.Snapshot(d.lease.original)
	if !ok {
		return
	}
	if cur.Matches(d.lease.applied) {
		_, _ = backend.Write(d.lease.original, cur)
	}
}

// Shutdown immediately restores volume if still owned by this ducker.
func (d *DuckState) Shutdown(backend VolumeBackend) {
	if backend != nil {
		d.restoreImmediately(backend)
	}
	d.lease = nil
	d.transition = nil
	d.DuckSettled = false
}

func computeFadeSteps(original, start, target OutputVolumeSnapshot) int {
	var rel float32
	n := min(len(original.Values), min(len(start.Values), len(target.Values)))
	for i := range n {
		if original.Values[i].Value > VolumeEpsilon {
			cand := float32(math.Abs(float64(target.Values[i].Value-start.Values[i].Value))) / original.Values[i].Value
			if cand > rel {
				rel = cand
			}
		}
	}
	if rel < VolumeFadeMinRelTravel {
		rel = VolumeFadeMinRelTravel
	}
	if rel > VolumeFadeMaxRelTravel {
		rel = VolumeFadeMaxRelTravel
	}
	progress := (rel - VolumeFadeMinRelTravel) / (VolumeFadeMaxRelTravel - VolumeFadeMinRelTravel)
	durationMS := VolumeFadeMinMS + (VolumeFadeMaxMS-VolumeFadeMinMS)*progress
	steps := int(math.Ceil(float64(durationMS/float32(VolumeFadeFrame.Milliseconds())))) + 1
	if steps < VolumeMinFadeSteps {
		return VolumeMinFadeSteps
	}
	if steps > VolumeMaxFadeSteps {
		return VolumeMaxFadeSteps
	}
	return steps
}

type volumeCmdKind uint8

const (
	cmdSetActive volumeCmdKind = iota
	cmdConfigure
	cmdShutdown
)

type volumeCmd struct {
	kind     volumeCmdKind
	active   bool
	fraction float32
}

// OutputVolumeDucker runs DuckState on a dedicated worker goroutine so all
// CoreAudio/WASAPI/PulseAudio calls are serialized without blocking recording.
// Commands are coalesced under a mutex with a 1-buffered wakeup signal so
// SetActive(false) / restore requests can never be silently dropped.
type OutputVolumeDucker struct {
	mu              sync.Mutex
	hasPending      bool
	pendingCmd      volumeCmd
	shutdownPending bool
	notifyCh        chan struct{}
	done            chan struct{}
	once            sync.Once
}

// NewOutputVolumeDucker starts a background volume ducking worker.
func NewOutputVolumeDucker(backend VolumeBackend, initialFraction float32) *OutputVolumeDucker {
	d := &OutputVolumeDucker{
		notifyCh: make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	if backend == nil {
		close(d.done)
		return d
	}
	go func() {
		defer close(d.done)
		state := NewDuckState(initialFraction)
		drainAndApply := func() bool {
			d.mu.Lock()
			if d.shutdownPending {
				d.mu.Unlock()
				state.Shutdown(backend)
				return false
			}
			has := d.hasPending
			cmd := d.pendingCmd
			d.hasPending = false
			d.mu.Unlock()
			if has {
				applyVolumeCmd(state, cmd)
			}
			state.Tick(backend)
			return true
		}
		for {
			if state.Quiescent() {
				<-d.notifyCh
				if !drainAndApply() {
					return
				}
				continue
			}

			timer := time.NewTimer(state.NextWait())
			select {
			case <-d.notifyCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				if !drainAndApply() {
					return
				}
			case <-timer.C:
				state.Tick(backend)
			}
		}
	}()
	return d
}

func (d *OutputVolumeDucker) signal() {
	select {
	case d.notifyCh <- struct{}{}:
	default:
	}
}

func applyVolumeCmd(state *DuckState, cmd volumeCmd) {
	switch cmd.kind {
	case cmdSetActive:
		state.SetActive(cmd.active)
	case cmdConfigure:
		state.Configure(cmd.active, cmd.fraction)
	}
}

// SetActive toggles volume ducking asynchronously without dropping updates.
func (d *OutputVolumeDucker) SetActive(active bool) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.shutdownPending {
		d.mu.Unlock()
		return
	}
	if d.hasPending && d.pendingCmd.kind == cmdConfigure {
		d.pendingCmd.active = active
	} else {
		d.pendingCmd = volumeCmd{kind: cmdSetActive, active: active}
		d.hasPending = true
	}
	d.mu.Unlock()
	d.signal()
}

// Configure updates active state and retained volume fraction asynchronously.
func (d *OutputVolumeDucker) Configure(active bool, fraction float32) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.shutdownPending {
		d.mu.Unlock()
		return
	}
	d.pendingCmd = volumeCmd{kind: cmdConfigure, active: active, fraction: fraction}
	d.hasPending = true
	d.mu.Unlock()
	d.signal()
}

// Shutdown restores volume immediately if owned and waits for worker exit.
func (d *OutputVolumeDucker) Shutdown() {
	if d == nil {
		return
	}
	d.once.Do(func() {
		d.mu.Lock()
		d.shutdownPending = true
		d.mu.Unlock()
		d.signal()
		<-d.done
	})
}
