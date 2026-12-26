// Package controller implements the decoupled VoiceKey orchestration state
// machine (Idle, Single, Pick, Compare) connecting platform hooks, microphone
// capture, isolated per-slot Opus encoding, recognition providers, and Jev pick.
package controller

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// ErrSessionBusy is returned when StartSession or StartCompare is invoked while an active
// dictation/recognition session is already in progress.
var ErrSessionBusy = errors.New("controller: session already active")

// ErrPendingConfirmation is returned when StartSession or StartCompare is invoked while an
// uninjected pending transcript (from a mid-stream focus/caret change) is awaiting user confirmation
// or dismissal, preventing accidental overwrite of dictated text.
var ErrPendingConfirmation = errors.New("controller: pending transcript awaiting user confirmation or dismissal")

// FocusChangedWarning is surfaced on HudSnapshot.Err when streaming diff-rewrite halts
// destructive backspaces due to a focus or caret change and waits for user confirmation.
const FocusChangedWarning = "焦点或光标已变更，待确认提交"

// Default timeouts matching VoiceKey's controller.rs.
const (
	DefaultPostSpeechSilence = 1500 * time.Millisecond
	MinPostSpeechSilence     = 1000 * time.Millisecond
	MaxPostSpeechSilence     = 5000 * time.Millisecond
	DefaultNoSpeechTimeout   = 8000 * time.Millisecond
	DefaultPostStopTimeout   = 15 * time.Second
	DefaultVolumeRestoreWait = 450 * time.Millisecond
	DefaultPickGrace         = 2500 * time.Millisecond
	FocusRestoreDelay        = 80 * time.Millisecond
)

type capturePhase uint8

const (
	phaseIdle capturePhase = iota
	phasePrewarm
	phaseStarting // provider StartSession handshakes or ordered preroll/queue flush in flight
	phaseLive
	phaseStopping
)

type bufferedFrame struct {
	pcm   []int16
	level float32
}

// genAudioQueue isolates per-generation handshake frames and sequence numbering so a
// cancelled older generation exiting its flush loop can never zero or corrupt a newer
// generation's buffered frames.
type genAudioQueue struct {
	gen          uint64
	handshakeBuf []bufferedFrame
	seq          uint32
}

// SlotOpusEncoder is a dedicated per-session-slot stateful Opus encoder instance.
type SlotOpusEncoder interface {
	Encode(ctx context.Context, pcm []int16) ([]byte, uint32, error)
	Close(ctx context.Context) error
}

// OpusEncoderFactory creates an isolated stateful Opus encoder for one session slot.
type OpusEncoderFactory func(ctx context.Context, spec vktypes.AudioSpec) (SlotOpusEncoder, error)

// OpusEncodeFunc encodes a mono PCM16 frame to Opus bytes and OPUS_GET_FINAL_RANGE.
type OpusEncodeFunc func(ctx context.Context, cfg vktypes.AudioSpec, pcm []int16) ([]byte, uint32, error)

// JevPickFunc selects the best candidate index among finalized transcripts.
type JevPickFunc func(ctx context.Context, candidates []CandidateRow) (int, error)

// Mode identifies the active controller orchestration mode.
type Mode uint8

const (
	ModeIdle Mode = iota
	ModeSingle
	ModePick
	ModeCompare
)

func (m Mode) String() string {
	switch m {
	case ModeIdle:
		return "idle"
	case ModeSingle:
		return "single"
	case ModePick:
		return "pick"
	case ModeCompare:
		return "compare"
	default:
		return "unknown"
	}
}

// RowState tracks an individual channel row inside Pick or Compare mode.
type RowState uint8

const (
	RowListen RowState = iota
	RowWait
	RowFinal
	RowError
	RowSkip
)

func (s RowState) String() string {
	switch s {
	case RowListen:
		return "listen"
	case RowWait:
		return "wait"
	case RowFinal:
		return "final"
	case RowError:
		return "error"
	case RowSkip:
		return "skip"
	default:
		return "unknown"
	}
}

// JevState tracks automatic candidate ranking progress.
type JevState uint8

const (
	JevIdle JevState = iota
	JevBusy
	JevFailed
)

// CandidateRow is a snapshot of one channel's progress in Pick or Compare mode.
type CandidateRow struct {
	ProviderID string `json:"provider_id"`
	Name       string `json:"name"`
	Text       string `json:"text"`
	State      RowState `json:"state"`
	LatencyMS  uint64 `json:"latency_ms"`
	Err        string `json:"err,omitempty"`
}

// HudSnapshot is pushed to the floating HUD view.
type HudSnapshot struct {
	Mode           Mode
	Recording      bool
	StreamTyping   bool
	ProviderLabel  string
	PendingConfirm bool
	Level          float32
	Text           string
	Err            string
}

// PickSnapshot is pushed to the Pick candidate panel view.
type PickSnapshot struct {
	Mode      Mode
	Recording bool
	Rows      []CandidateRow
	Selected  int
	Jev       JevState
}

// Settings holds runtime controller preferences.
type Settings struct {
	ActiveProviderID    string
	MultiProviderIDs    []string
	PickMode            bool
	PickCounts          map[string]int
	LastPick            string
	StreamTyping        bool
	LiveTextDisabled    bool
	SilenceStopDisabled bool
	StripPunctuation    bool
	AddTrailingSpace    bool
	PostSpeechSilence   time.Duration
	NoSpeechTimeout     time.Duration
	PostStopTimeout     time.Duration
	PickGrace           time.Duration
	FramePace           time.Duration
	ToastDuration       time.Duration
	VolumeDuckEnabled   bool
	VolumeFraction      float32
	JevEnabled          bool
}

// DefaultSettings returns VoiceKey's recommended defaults.
func DefaultSettings() Settings {
	return Settings{
		PostSpeechSilence: DefaultPostSpeechSilence,
		NoSpeechTimeout:   DefaultNoSpeechTimeout,
		PostStopTimeout:   DefaultPostStopTimeout,
		PickGrace:         DefaultPickGrace,
		VolumeFraction:    0.25,
	}
}

func (s *Settings) sanitize() {
	if s.PostSpeechSilence < MinPostSpeechSilence {
		s.PostSpeechSilence = DefaultPostSpeechSilence
	}
	if s.PostSpeechSilence > MaxPostSpeechSilence {
		s.PostSpeechSilence = MaxPostSpeechSilence
	}
	if s.NoSpeechTimeout <= 0 {
		s.NoSpeechTimeout = DefaultNoSpeechTimeout
	}
	if s.PostStopTimeout <= 0 {
		s.PostStopTimeout = DefaultPostStopTimeout
	}
	if s.PickGrace <= 0 {
		s.PickGrace = DefaultPickGrace
	}
}

// Callbacks receive decoupled UI updates from the controller.
type Callbacks struct {
	OnHud             func(HudSnapshot)
	OnPick            func(PickSnapshot)
	OnCompare         func([]CandidateRow)
	OnChime           func(audio.SoundEvent)
	OnCandidateChosen func(providerID, text string)
}

// Controller orchestrates hotkeys, capture, VAD auto-stop, providers, volume ducking, and output.
type Controller struct {
	mu             sync.Mutex
	backend        platform.Backend
	capture        audio.Capture
	newOpusEncoder OpusEncoderFactory
	opusEncode     OpusEncodeFunc
	jevPick        JevPickFunc
	ducker         *platform.OutputVolumeDucker
	providers      map[string]vktypes.Provider
	providerOrd    []string
	settings       Settings
	callbacks      Callbacks

	mode          Mode
	phase         capturePhase
	recording     bool
	stopPending   bool
	autoStop      bool
	heardVoice    bool
	startedAt     time.Time
	lastVoice     time.Time
	stoppedAt     time.Time
	ducked        bool
	gen           uint64
	timeoutToken  uint64
	jevToken      uint64
	jevState      JevState
	manualPicked  bool
	userPicked    bool
	choosePending bool
	chimeGen      atomic.Uint64

	lastLevel   float32
	liveText    string
	lastErr     string
	preroll     *audio.PrerollRing
	audioQ      *genAudioQueue
	typer       *platform.Typer
	pendingText string
	frontApp    platform.FrontApp
	sessions    []sessionSlot
	rows        []CandidateRow
	selected    int
	graceArm    bool
	graceTok    uint64
	pickTimer   *time.Timer
	stopTimer   *time.Timer
	hardTimer   *time.Timer
	toastTimer  *time.Timer
	nowFn       func() time.Time
	sleepFn     func(time.Duration)
	sessionCt   context.Context
	sessionCn   context.CancelFunc
}

type sessionSlot struct {
	provider vktypes.Provider
	session  vktypes.Session
	opusEnc  SlotOpusEncoder
	seqOffset uint32
	rowIdx   int
	done     bool
	text     string
	err      string
}

// Config groups dependencies for NewController.
type Config struct {
	Backend        platform.Backend
	Capture        audio.Capture
	NewOpusEncoder OpusEncoderFactory
	OpusEncode     OpusEncodeFunc
	JevPick        JevPickFunc
	Providers      []vktypes.Provider
	Settings       Settings
	Callbacks      Callbacks
}

// NewController constructs a ready-to-use Controller.
func NewController(cfg Config) *Controller {
	cfg.Settings.sanitize()
	c := &Controller{
		backend:        cfg.Backend,
		capture:        cfg.Capture,
		newOpusEncoder: cfg.NewOpusEncoder,
		opusEncode:     cfg.OpusEncode,
		jevPick:        cfg.JevPick,
		providers:      make(map[string]vktypes.Provider, len(cfg.Providers)),
		settings:       cfg.Settings,
		callbacks:      cfg.Callbacks,
		preroll:        audio.NewPrerollRing(audio.PrerollFrames),
		nowFn:          time.Now,
		sleepFn:        time.Sleep,
	}
	if cfg.Backend != nil {
		if vb := cfg.Backend.Volume(); vb != nil {
			c.ducker = platform.NewOutputVolumeDucker(vb, cfg.Settings.VolumeFraction)
		}
	}
	for _, p := range cfg.Providers {
		if p == nil {
			continue
		}
		id := p.Manifest().ID
		if _, exists := c.providers[id]; !exists {
			c.providerOrd = append(c.providerOrd, id)
		}
		c.providers[id] = p
	}
	return c
}

// SetProviders replaces the registered providers atomically (used on plugin reload/hot-reload).
func (c *Controller) SetProviders(list []vktypes.Provider) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.providers = make(map[string]vktypes.Provider, len(list))
	c.providerOrd = c.providerOrd[:0]
	for _, p := range list {
		if p == nil {
			continue
		}
		id := p.Manifest().ID
		if _, exists := c.providers[id]; !exists {
			c.providerOrd = append(c.providerOrd, id)
		}
		c.providers[id] = p
	}
}

// SetClock overrides wall clock and sleep delay (for deterministic unit tests).
func (c *Controller) SetClock(now func() time.Time, sleep func(time.Duration)) {
	c.mu.Lock()
	if now != nil {
		c.nowFn = now
	}
	if sleep != nil {
		c.sleepFn = sleep
	}
	c.mu.Unlock()
}

// UpdateSettings updates runtime settings atomically.
func (c *Controller) UpdateSettings(s Settings) {
	s.sanitize()
	c.mu.Lock()
	c.settings = s
	ducker := c.ducker
	ducking := c.recording && s.VolumeDuckEnabled
	if ducking {
		c.ducked = true
	} else if !s.VolumeDuckEnabled {
		c.ducked = false
	}
	c.mu.Unlock()
	if ducker != nil {
		ducker.Configure(ducking, s.VolumeFraction)
	}
}

// Mode returns the current orchestration mode.
func (c *Controller) Mode() Mode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}

// IsRecording reports whether microphone capture is currently active.
func (c *Controller) IsRecording() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recording
}

// IsAutoStop reports whether the active session was initiated as Tap-to-Talk (autoStop).
func (c *Controller) IsAutoStop() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.autoStop
}

// LastError returns the most recent controller or microphone/provider error string.
func (c *Controller) LastError() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// Rows returns a snapshot of the current Pick/Compare rows.
func (c *Controller) Rows() []CandidateRow {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CandidateRow, len(c.rows))
	copy(out, c.rows)
	return out
}

// SelectedIndex returns the currently highlighted candidate row index in Pick mode.
func (c *Controller) SelectedIndex() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.selected
}

// PendingTranscript returns any uninjected transcript buffered when streaming diff-rewrite
// halted destructive backspaces due to a focus or caret change.
func (c *Controller) PendingTranscript() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pendingText
}

func (c *Controller) formatOutputTextLocked(s string) string {
	if s == "" {
		return ""
	}
	if c.settings.StripPunctuation {
		s = strings.TrimRight(s, "。，、！？；：.,!?;: ")
	}
	if c.settings.AddTrailingSpace && s != "" && !strings.HasSuffix(s, " ") {
		s += " "
	}
	return s
}

func (c *Controller) formatOutputText(s string) string {
	if s == "" {
		return ""
	}
	c.mu.Lock()
	out := c.formatOutputTextLocked(s)
	c.mu.Unlock()
	return out
}

// ConfirmPendingCommit explicitly pastes/types the buffered PendingTranscript into the
// currently focused window at the user's request. If paste/type fails, pendingText is
// retained fail-closed and surfaced on the HUD so dictated text is never lost.
func (c *Controller) ConfirmPendingCommit(ctx context.Context) error {
	c.mu.Lock()
	txt := c.pendingText
	backend := c.backend
	c.mu.Unlock()
	if txt == "" {
		return nil
	}
	formatted := c.formatOutputText(txt)
	if backend != nil {
		if err := pasteOrTypeText(ctx, backend, formatted); err != nil {
			c.emitHudExplicit(0, txt, fmt.Sprintf("%s（提交失败: %v）", FocusChangedWarning, err), true)
			return err
		}
	}
	c.mu.Lock()
	if c.pendingText == txt {
		c.pendingText = ""
	}
	c.mu.Unlock()
	c.emitHudExplicit(0, "", "", true)
	return nil
}

// DismissPendingCommit explicitly discards any uninjected PendingTranscript and hides the HUD.
func (c *Controller) DismissPendingCommit() {
	c.mu.Lock()
	hadPending := c.pendingText != ""
	c.pendingText = ""
	c.mu.Unlock()
	if hadPending {
		c.emitHudExplicit(0, "", "", true)
	}
}

// HandleHotEvent routes a hotkey event into the controller state machine.
func (c *Controller) HandleHotEvent(ctx context.Context, ev platform.HotEvent) error {
	switch ev.Kind {
	case platform.HotPress:
		c.Prewarm(ctx)
		return nil
	case platform.HotLongPress:
		return c.StartSession(ctx, false)
	case platform.HotRelease:
		// Tap-to-talk sessions are stopped by silence VAD or a second Tap; releasing
		// a modifier after >300ms must not prematurely terminate a Tap session.
		if !c.IsAutoStop() && c.Mode() != ModeCompare {
			return c.StopRecording(ctx)
		}
		return nil
	case platform.HotTap:
		if c.Mode() == ModeCompare {
			return nil
		}
		if c.IsRecording() {
			return c.StopRecording(ctx)
		}
		if c.Mode() == ModePick {
			// If Pick panel is open after recording finished: commit selected Final row if ready,
			// otherwise cancel cleanly so the user never gets stuck in ErrSessionBusy.
			rows := c.Rows()
			sel := c.SelectedIndex()
			if sel >= 0 && sel < len(rows) && rows[sel].State == RowFinal && rows[sel].Text != "" {
				return c.ChooseCandidate(ctx, sel)
			}
			c.CancelSession()
			return nil
		}
		if c.Mode() != ModeIdle {
			c.CancelSession()
			return nil
		}
		return c.StartSession(ctx, true)
	case platform.HotCancel:
		if !c.IsRecording() && c.Mode() == ModeIdle {
			c.CancelSession()
		}
		return nil
	case platform.HotEscape:
		if c.Mode() != ModeIdle {
			c.CancelSession()
		} else if c.PendingTranscript() != "" {
			c.DismissPendingCommit()
		}
		return nil
	case platform.HotPick:
		return c.HandlePickKey(ctx, ev.Pick)
	default:
		return nil
	}
}

// onCaptureFrame is the single unified microphone callback used across PREWARM -> STARTING -> LIVE,
// guaranteeing strict FIFO frame ordering, atomic preroll push/drain, and per-generation queue isolation.
func (c *Controller) onCaptureFrame(pcm []int16, level float32) {
	cp := make([]int16, len(pcm))
	copy(cp, pcm)

	c.mu.Lock()
	switch c.phase {
	case phasePrewarm:
		c.preroll.Push(cp)
		c.mu.Unlock()
		return
	case phaseStarting:
		if c.audioQ != nil {
			c.audioQ.handshakeBuf = append(c.audioQ.handshakeBuf, bufferedFrame{pcm: cp, level: level})
		}
		c.mu.Unlock()
		return
	case phaseLive:
		gen := c.gen
		c.mu.Unlock()
		c.dispatchLiveFrame(gen, cp, level)
		return
	default:
		c.mu.Unlock()
		return
	}
}

// Prewarm starts buffering microphone audio into the 1s preroll ring and prewarms active providers.
func (c *Controller) Prewarm(ctx context.Context) {
	c.mu.Lock()
	if c.recording || c.mode != ModeIdle || c.phase != phaseIdle || c.pendingText != "" {
		c.mu.Unlock()
		return
	}
	c.phase = phasePrewarm
	targets := c.selectProvidersLocked(false)
	capDev := c.capture
	c.mu.Unlock()

	for _, p := range targets {
		go func(pr vktypes.Provider) {
			_ = pr.Prewarm(ctx)
		}(p)
	}
	if capDev != nil {
		if err := capDev.Start(ctx, c.onCaptureFrame); err != nil {
			c.mu.Lock()
			if c.phase == phasePrewarm {
				c.phase = phaseIdle
			}
			c.mu.Unlock()
		}
	}
}

// StartSession begins Single or Pick dictation.
func (c *Controller) StartSession(ctx context.Context, autoStop bool) error {
	c.mu.Lock()
	// If ModePick finished with zero usable Final rows (all RowError/RowSkip) and is only lingering
	// for toast visibility, clear it immediately so the user can start a fresh session right away.
	if !c.recording && c.mode == ModePick && c.allRowsFailedLocked() {
		c.resetToIdleLocked()
	}
	if c.recording || c.mode != ModeIdle {
		c.mu.Unlock()
		return ErrSessionBusy
	}
	if c.pendingText != "" {
		c.mu.Unlock()
		return ErrPendingConfirmation
	}
	targets := c.selectProvidersLocked(false)
	if len(targets) == 0 {
		c.mu.Unlock()
		return errors.New("controller: no recognition provider configured")
	}
	mode := ModeSingle
	if c.settings.PickMode && len(targets) > 1 {
		mode = ModePick
	}
	return c.startLocked(ctx, mode, targets, autoStop)
}

func (c *Controller) allRowsFailedLocked() bool {
	if len(c.rows) == 0 {
		return true
	}
	for _, r := range c.rows {
		if r.State == RowListen || r.State == RowWait || r.State == RowFinal {
			return false
		}
	}
	return true
}

func (c *Controller) resetToIdleLocked() {
	c.cancelTimersLocked()
	c.mode = ModeIdle
	c.phase = phaseIdle
	c.recording = false
	c.stopPending = false
	c.choosePending = false
	c.audioQ = nil
	if c.sessionCn != nil {
		c.sessionCn()
		c.sessionCn = nil
	}
}

// StartCompare begins a side-by-side multi-engine latency benchmark.
func (c *Controller) StartCompare(ctx context.Context, providerIDs []string) error {
	c.mu.Lock()
	if !c.recording && c.mode == ModePick && c.allRowsFailedLocked() {
		c.resetToIdleLocked()
	}
	if c.recording || c.mode != ModeIdle {
		c.mu.Unlock()
		return ErrSessionBusy
	}
	if c.pendingText != "" {
		c.mu.Unlock()
		return ErrPendingConfirmation
	}
	var targets []vktypes.Provider
	for _, id := range providerIDs {
		if p, ok := c.providers[id]; ok {
			targets = append(targets, p)
		}
	}
	if len(targets) == 0 {
		targets = c.selectProvidersLocked(true)
	}
	if len(targets) == 0 {
		c.mu.Unlock()
		return errors.New("controller: no providers available for compare")
	}
	return c.startLocked(ctx, ModeCompare, targets, true)
}

func (c *Controller) selectProvidersLocked(all bool) []vktypes.Provider {
	if all {
		out := make([]vktypes.Provider, 0, len(c.providerOrd))
		for _, id := range c.providerOrd {
			// Skip synthetic group/* wrappers in Compare so individual engines are benchmarked cleanly.
			if strings.HasPrefix(id, "group/") {
				continue
			}
			out = append(out, c.providers[id])
		}
		return out
	}
	if c.settings.PickMode && len(c.settings.MultiProviderIDs) > 0 {
		ids := make([]string, 0, len(c.settings.MultiProviderIDs))
		for _, id := range c.settings.MultiProviderIDs {
			if _, ok := c.providers[id]; ok {
				ids = append(ids, id)
			}
		}
		if len(c.settings.PickCounts) > 0 {
			counts := c.settings.PickCounts
			slices.SortStableFunc(ids, func(a, b string) int {
				ca, cb := counts[a], counts[b]
				if ca > cb {
					return -1
				}
				if ca < cb {
					return 1
				}
				return 0
			})
		}
		out := make([]vktypes.Provider, 0, len(ids))
		for _, id := range ids {
			out = append(out, c.providers[id])
		}
		if len(out) > 0 {
			return out
		}
	}
	if p, ok := c.providers[c.settings.ActiveProviderID]; ok {
		return []vktypes.Provider{p}
	}
	if len(c.providerOrd) > 0 {
		return []vktypes.Provider{c.providers[c.providerOrd[0]]}
	}
	return nil
}

func (c *Controller) closeSlotEncoders(slots []sessionSlot) {
	for i := range slots {
		if slots[i].opusEnc != nil {
			_ = slots[i].opusEnc.Close(context.Background())
			slots[i].opusEnc = nil
		}
	}
}

func (c *Controller) startLocked(ctx context.Context, mode Mode, targets []vktypes.Provider, autoStop bool) error {
	c.cancelTimersLocked()
	prevSlots := c.sessions
	c.sessions = nil

	c.gen++
	gen := c.gen
	q := &genAudioQueue{gen: gen}
	c.audioQ = q

	c.jevToken++
	c.jevState = JevIdle
	c.manualPicked = false
	c.userPicked = false
	c.choosePending = false
	c.graceArm = false
	c.graceTok++
	c.chimeGen.Add(1)

	now := c.nowFn()
	c.mode = mode
	c.phase = phaseStarting
	c.recording = true
	c.stopPending = false
	c.autoStop = autoStop
	c.heardVoice = false
	c.startedAt = now
	c.lastVoice = now
	c.lastLevel = 0
	c.liveText = ""
	c.lastErr = ""
	c.selected = 0
	c.rows = make([]CandidateRow, len(targets))
	c.sessions = make([]sessionSlot, len(targets))

	prerollFrames := c.preroll.Drain()

	if c.backend != nil {
		c.frontApp = c.backend.FrontApplication()
		if mode == ModeSingle && c.settings.StreamTyping {
			c.typer = platform.NewTyperForTarget(c.backend, c.frontApp)
		} else {
			c.typer = nil
		}
	}

	c.ducked = c.settings.VolumeDuckEnabled && c.ducker != nil
	if c.ducked {
		c.ducker.Configure(true, c.settings.VolumeFraction)
	}

	sessCtx, sessCancel := context.WithCancel(ctx)
	c.sessionCt = sessCtx
	c.sessionCn = sessCancel

	type pendingStart struct {
		idx  int
		prov vktypes.Provider
	}
	pending := make([]pendingStart, len(targets))
	lastPick := c.settings.LastPick
	for i, p := range targets {
		m := p.Manifest()
		c.rows[i] = CandidateRow{
			ProviderID: m.ID,
			Name:       m.Name,
			State:      RowListen,
		}
		c.sessions[i] = sessionSlot{
			provider: p,
			rowIdx:   i,
		}
		if mode == ModePick && lastPick != "" && m.ID == lastPick {
			c.selected = i
			c.userPicked = true
		}
		pending[i] = pendingStart{idx: i, prov: p}
	}

	onChime := c.callbacks.OnChime
	capture := c.capture
	opusFactory := c.newOpusEncoder
	framePace := c.settings.FramePace
	c.mu.Unlock()

	if len(prevSlots) > 0 {
		go c.closeSlotEncoders(prevSlots)
	}

	// Open microphone capture FIRST and surface hardware/permission errors immediately!
	if capture != nil {
		c.mu.Lock()
		canOpenCap := c.gen == gen && !c.stopPending && c.phase == phaseStarting
		c.mu.Unlock()
		if canOpenCap {
			if capErr := capture.Start(sessCtx, c.onCaptureFrame); capErr != nil {
				c.mu.Lock()
				if c.gen == gen {
					errMsg := "无法打开麦克风: " + capErr.Error()
					c.lastErr = errMsg
					ducked := c.ducked
					ducker := c.ducker
					c.ducked = false
					c.resetToIdleLocked()
					c.mu.Unlock()
					if ducked && ducker != nil {
						ducker.SetActive(false)
					}
					c.playChimeAfterDuckRestore(audio.SoundError)
					c.showTransientHudToast(gen, "", errMsg)
				} else {
					c.mu.Unlock()
				}
				return capErr
			}
			c.mu.Lock()
			mustStopCap := c.gen != gen || c.stopPending
			c.mu.Unlock()
			if mustStopCap {
				_ = capture.Stop()
			}
		}
	}

	if onChime != nil {
		onChime(audio.SoundStart)
	}
	if mode == ModeSingle {
		c.emitHud(0, "", "")
	} else {
		// Hide any leftover HUD toast before showing Pick or Compare
		c.emitHudExplicit(0, "", "", false)
	}
	c.emitPick()
	c.emitCompare()

	// Dial all target providers CONCURRENTLY so multi-channel Pick/Compare never stalls serially.
	type dialResult struct {
		slotIdx int
		sess    vktypes.Session
		opusEnc SlotOpusEncoder
		err     error
	}
	results := make([]dialResult, len(pending))
	var wg sync.WaitGroup
	for i, item := range pending {
		wg.Add(1)
		go func(outIdx int, it pendingStart) {
			defer wg.Done()
			var slotEnc SlotOpusEncoder
			spec := it.prov.Manifest().Audio
			if spec.Codec == vktypes.CodecOpus && opusFactory != nil {
				enc, encErr := opusFactory(sessCtx, spec)
				if encErr != nil {
					results[outIdx] = dialResult{slotIdx: it.idx, err: fmt.Errorf("opus init: %w", encErr)}
					return
				}
				slotEnc = enc
			}
			sessID := fmt.Sprintf("vk-%d-%d", gen, it.idx)
			sess, err := it.prov.StartSession(sessCtx, sessID, func(ev vktypes.TranscriptEvent) {
				c.handleTranscriptEvent(gen, it.idx, ev)
			})
			if err != nil && slotEnc != nil {
				_ = slotEnc.Close(context.Background())
				slotEnc = nil
			}
			results[outIdx] = dialResult{slotIdx: it.idx, sess: sess, opusEnc: slotEnc, err: err}
		}(i, item)
	}
	wg.Wait()

	var failedSlots []int
	c.mu.Lock()
	if c.gen != gen {
		q.handshakeBuf = nil
		c.mu.Unlock()
		for _, r := range results {
			if r.sess != nil {
				_ = r.sess.Cancel()
			}
			if r.opusEnc != nil {
				_ = r.opusEnc.Close(context.Background())
			}
		}
		return nil
	}
	for _, r := range results {
		if r.err != nil {
			c.rows[r.slotIdx].State = RowError
			c.rows[r.slotIdx].Err = r.err.Error()
			c.sessions[r.slotIdx].done = true
			c.sessions[r.slotIdx].err = r.err.Error()
			c.lastErr = r.err.Error()
			failedSlots = append(failedSlots, r.slotIdx)
			continue
		}
		c.sessions[r.slotIdx].session = r.sess
		c.sessions[r.slotIdx].opusEnc = r.opusEnc
	}
	c.mu.Unlock()

	if len(failedSlots) > 0 {
		c.onRowUpdated(gen)
	}

	// Prepend per-provider LeadSilenceMS (200ms = 10 zero frames on real cloud ASRs; 0 when LeadSilenceMS == 0)
	// before flushing prerollFrames + q.handshakeBuf in strict FIFO order.
	zeroPCM := make([]int16, audio.FrameSamples)
	c.mu.Lock()
	if c.gen == gen {
		slotsSnap := make([]sessionSlot, len(c.sessions))
		copy(slotsSnap, c.sessions)
		c.mu.Unlock()

		maxLead := 0
		for i := range slotsSnap {
			if slotsSnap[i].session != nil && !slotsSnap[i].done {
				lf := slotsSnap[i].provider.Manifest().Audio.LeadSilenceMS / 20
				if lf > maxLead {
					maxLead = lf
				}
			}
		}
		for lfIdx := 0; lfIdx < maxLead; lfIdx++ {
			c.mu.Lock()
			if c.gen != gen {
				c.mu.Unlock()
				return nil
			}
			c.mu.Unlock()
			for i := range slotsSnap {
				if slotsSnap[i].session == nil || slotsSnap[i].done {
					continue
				}
				needLead := slotsSnap[i].provider.Manifest().Audio.LeadSilenceMS / 20
				if lfIdx < needLead {
					seq := uint32(lfIdx + 1)
					if !c.sendPCMToSlot(sessCtx, gen, i, &slotsSnap[i], zeroPCM, seq) {
						slotsSnap[i].done = true
					} else {
						c.mu.Lock()
						if c.gen == gen && i < len(c.sessions) {
							c.sessions[i].seqOffset = seq
						}
						c.mu.Unlock()
					}
				}
			}
			if framePace > 0 && lfIdx+1 < maxLead {
				pace := framePace
				if pace > 3*time.Millisecond {
					pace = 3 * time.Millisecond
				}
				time.Sleep(pace)
			}
		}
	} else {
		c.mu.Unlock()
		return nil
	}

	// Flush preroll frames followed by this generation's q.handshakeBuf in strict FIFO order
	// before flipping phaseStarting -> phaseLive. Never touch c.audioQ if superseded!
	firstPass := true
	for {
		c.mu.Lock()
		if c.gen != gen || c.audioQ != q {
			q.handshakeBuf = nil
			c.mu.Unlock()
			return nil
		}
		var batch []bufferedFrame
		if firstPass && len(prerollFrames) > 0 {
			batch = make([]bufferedFrame, 0, len(prerollFrames)+len(q.handshakeBuf))
			for _, pf := range prerollFrames {
				lvl, _ := audio.ComputeLevelDBFS(pf)
				batch = append(batch, bufferedFrame{pcm: pf, level: lvl})
			}
		}
		firstPass = false
		if len(q.handshakeBuf) > 0 {
			batch = append(batch, q.handshakeBuf...)
			q.handshakeBuf = nil
		}
		if len(batch) == 0 {
			if c.stopPending {
				c.phase = phaseStopping
				slots := make([]sessionSlot, len(c.sessions))
				copy(slots, c.sessions)
				c.mu.Unlock()
				if capture != nil {
					_ = capture.Stop()
				}
				for i := range slots {
					if slots[i].session != nil && !slots[i].done {
						_ = slots[i].session.Finish(context.Background())
					}
				}
				c.emitPick()
				c.emitCompare()
				return nil
			}
			c.phase = phaseLive
			c.mu.Unlock()
			return nil
		}
		slots := make([]sessionSlot, len(c.sessions))
		copy(slots, c.sessions)
		startSeq := q.seq
		q.seq += uint32(len(batch))
		c.mu.Unlock()

		for idx, bf := range batch {
			baseSeq := startSeq + uint32(idx+1)
			if audio.IsSpeech(bf.level) {
				c.mu.Lock()
				if c.gen == gen {
					c.heardVoice = true
					c.lastVoice = c.nowFn()
				}
				c.mu.Unlock()
			}
			for i := range slots {
				if slots[i].session != nil && !slots[i].done {
					seq := slots[i].seqOffset + baseSeq
					if !c.sendPCMToSlot(sessCtx, gen, i, &slots[i], bf.pcm, seq) {
						slots[i].done = true
					}
				}
			}
			if framePace > 0 && idx+1 < len(batch) {
				pace := framePace
				if pace > 3*time.Millisecond {
					pace = 3 * time.Millisecond
				}
				time.Sleep(pace)
			}
		}
	}
}

func (c *Controller) dispatchLiveFrame(gen uint64, pcm []int16, level float32) {
	c.mu.Lock()
	if c.gen != gen || !c.recording || c.phase != phaseLive || c.audioQ == nil || c.audioQ.gen != gen {
		c.mu.Unlock()
		return
	}
	now := c.nowFn()
	c.lastLevel = level
	if audio.IsSpeech(level) {
		c.heardVoice = true
		c.lastVoice = now
	}
	c.audioQ.seq++
	baseSeq := c.audioQ.seq
	ctx := c.sessionCt
	mode := c.mode
	curText := c.liveText
	if c.settings.LiveTextDisabled {
		curText = ""
	}
	slots := make([]sessionSlot, len(c.sessions))
	copy(slots, c.sessions)

	shouldAutoStop := false
	if c.autoStop && !c.settings.SilenceStopDisabled {
		if c.heardVoice && now.Sub(c.lastVoice) >= c.settings.PostSpeechSilence {
			shouldAutoStop = true
		} else if !c.heardVoice && now.Sub(c.startedAt) >= c.settings.NoSpeechTimeout {
			shouldAutoStop = true
		}
	}
	c.mu.Unlock()

	for i := range slots {
		if slots[i].session != nil && !slots[i].done {
			c.sendPCMToSlot(ctx, gen, i, &slots[i], pcm, slots[i].seqOffset+baseSeq)
		}
	}
	if mode == ModeSingle {
		c.emitHud(level, curText, "")
	}

	if shouldAutoStop {
		_ = c.StopRecording(ctx)
	}
}

func (c *Controller) sendPCMToSlot(ctx context.Context, gen uint64, slotIdx int, slot *sessionSlot, pcm []int16, seq uint32) bool {
	spec := slot.provider.Manifest().Audio
	pcmCopy := make([]int16, len(pcm))
	copy(pcmCopy, pcm)

	frame := vktypes.EncodedFrame{
		Seq:   seq,
		PCM16: pcmCopy,
	}
	if spec.Codec == vktypes.CodecOpus {
		if slot.opusEnc != nil {
			data, finalRange, err := slot.opusEnc.Encode(ctx, pcmCopy)
			if err != nil {
				c.failProviderSlot(gen, slotIdx, slot.provider.Manifest().ID, fmt.Errorf("opus encode: %w", err))
				return false
			}
			frame.RawBytes = data
			frame.FinalRange = finalRange
		} else if c.opusEncode != nil {
			data, finalRange, err := c.opusEncode(ctx, spec, pcmCopy)
			if err != nil {
				c.failProviderSlot(gen, slotIdx, slot.provider.Manifest().ID, fmt.Errorf("opus encode: %w", err))
				return false
			}
			frame.RawBytes = data
			frame.FinalRange = finalRange
		} else {
			c.failProviderSlot(gen, slotIdx, slot.provider.Manifest().ID, errors.New("opus encoder unavailable"))
			return false
		}
	} else {
		frame.RawBytes = pcm16ToBytes(pcmCopy)
	}

	if err := slot.session.PushFrame(ctx, frame); err != nil {
		c.failProviderSlot(gen, slotIdx, slot.provider.Manifest().ID, err)
		return false
	}
	return true
}

func (c *Controller) failProviderSlot(gen uint64, slotIdx int, providerID string, err error) {
	c.mu.Lock()
	if c.gen != gen || slotIdx < 0 || slotIdx >= len(c.sessions) {
		c.mu.Unlock()
		return
	}
	if c.sessions[slotIdx].done {
		c.mu.Unlock()
		return
	}
	sess := c.sessions[slotIdx].session
	c.mu.Unlock()
	if sess != nil {
		_ = sess.Cancel()
	}
	c.handleTranscriptEvent(gen, slotIdx, vktypes.TranscriptEvent{
		ProviderID: providerID,
		Type:       vktypes.EventError,
		Message:    err.Error(),
	})
}

func pcm16ToBytes(pcm []int16) []byte {
	buf := make([]byte, len(pcm)*2)
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(s))
	}
	return buf
}

// StopRecording ends capture, restores volume, finishes provider sessions, and
// arms the 15s post-stop hard recognition timeout.
func (c *Controller) StopRecording(ctx context.Context) error {
	c.mu.Lock()
	if !c.recording {
		c.mu.Unlock()
		return nil
	}
	wasStarting := c.phase == phaseStarting
	c.recording = false
	c.stopPending = true
	if !wasStarting {
		c.phase = phaseStopping
	}
	c.stoppedAt = c.nowFn()
	gen := c.gen
	mode := c.mode
	curText := c.liveText
	if c.settings.LiveTextDisabled {
		curText = ""
	}
	c.timeoutToken++
	tok := c.timeoutToken
	postStop := c.settings.PostStopTimeout
	ducked := c.ducked
	ducker := c.ducker
	capture := c.capture
	slots := make([]sessionSlot, len(c.sessions))
	copy(slots, c.sessions)

	for i := range c.rows {
		if c.rows[i].State == RowListen {
			c.rows[i].State = RowWait
		}
	}
	c.hardTimer = time.AfterFunc(postStop, func() {
		c.onHardTimeout(gen, tok)
	})
	c.mu.Unlock()

	if capture != nil {
		_ = capture.Stop()
	}
	if ducked && ducker != nil {
		ducker.SetActive(false)
	}
	c.playChimeAfterDuckRestore(audio.SoundProcessing)

	if mode == ModeSingle {
		c.emitHud(0, curText, "")
	}
	if !wasStarting {
		for i := range slots {
			if slots[i].session != nil && !slots[i].done {
				_ = slots[i].session.Finish(ctx)
			}
		}
	}
	c.emitPick()
	c.emitCompare()
	return nil
}

func (c *Controller) playChimeAfterDuckRestore(ev audio.SoundEvent) {
	c.mu.Lock()
	onChime := c.callbacks.OnChime
	ducked := c.ducked
	stoppedAt := c.stoppedAt
	gen := c.chimeGen.Load()
	c.mu.Unlock()
	if onChime == nil {
		return
	}
	if !ducked {
		onChime(ev)
		return
	}
	elapsed := time.Since(stoppedAt)
	wait := DefaultVolumeRestoreWait - elapsed
	if wait <= 0 {
		onChime(ev)
		return
	}
	time.AfterFunc(wait, func() {
		if c.chimeGen.Load() == gen {
			onChime(ev)
		}
	})
}

func pasteOrTypeText(ctx context.Context, backend platform.Backend, text string) error {
	if backend == nil || text == "" {
		return nil
	}
	if err := backend.PasteText(ctx, text); err != nil {
		return backend.TypeText(text)
	}
	return nil
}

func (c *Controller) handleTranscriptEvent(gen uint64, slotIdx int, ev vktypes.TranscriptEvent) {
	c.mu.Lock()
	if c.gen != gen || slotIdx >= len(c.sessions) {
		c.mu.Unlock()
		return
	}
	slot := &c.sessions[slotIdx]
	if slot.done {
		c.mu.Unlock()
		return
	}
	row := &c.rows[slot.rowIdx]

	if ev.Type == vktypes.EventError || ev.Type == vktypes.EventAuthExpired {
		msg := ev.Message
		if msg == "" {
			msg = string(ev.Type)
		}
		slot.err = msg
		slot.done = true
		row.State = RowError
		row.Err = slot.err
		c.lastErr = slot.err
		if ev.LatencyMS > 0 {
			row.LatencyMS = uint64(ev.LatencyMS)
		}
		c.mu.Unlock()
		c.onRowUpdated(gen)
		return
	}

	if ev.Type == vktypes.EventFinal {
		mode := c.mode
		typer := c.typer
		if ev.Text != "" {
			slot.text = ev.Text
			row.Text = ev.Text
		} else if !(mode == ModeSingle && typer != nil && slot.text != "") {
			// Empty final transcript without already-streamed single-channel text
			slot.text = ""
			row.Text = ""
		}

		slot.done = true
		if ev.LatencyMS > 0 {
			row.LatencyMS = uint64(ev.LatencyMS)
		}
		text := c.formatOutputTextLocked(slot.text)
		slot.text = text
		row.Text = text

		if strings.TrimSpace(text) == "" && (mode == ModePick || mode == ModeCompare) {
			row.State = RowError
			row.Err = "没有识别到内容"
			slot.err = row.Err
		} else {
			row.State = RowFinal
		}
		if mode == ModeSingle && slotIdx == 0 {
			c.liveText = text
		}
		c.mu.Unlock()

		if mode == ModeSingle && typer != nil && text != "" {
			if uerr := typer.Update(text); errors.Is(uerr, platform.ErrTargetFocusChanged) || typer.Degraded() {
				c.mu.Lock()
				if c.gen == gen {
					c.pendingText = typer.Pending()
				}
				c.mu.Unlock()
			}
			typer.Finish()
		}
		c.onRowUpdated(gen)
		return
	}

	// Partial transcript update
	if ev.Text != "" && ev.Text != slot.text {
		c.heardVoice = true
		c.lastVoice = c.nowFn()
	}
	slot.text = ev.Text
	row.Text = ev.Text
	if ev.LatencyMS > 0 && row.LatencyMS == 0 {
		row.LatencyMS = uint64(ev.LatencyMS)
	}
	if slotIdx == 0 {
		c.liveText = ev.Text
	}
	lvl := c.lastLevel
	hudTxt := ev.Text
	if c.settings.LiveTextDisabled {
		hudTxt = ""
	}
	typer := c.typer
	mode := c.mode
	c.mu.Unlock()

	var hudWarning string
	if mode == ModeSingle && typer != nil {
		if uerr := typer.Update(ev.Text); errors.Is(uerr, platform.ErrTargetFocusChanged) || typer.Degraded() {
			c.mu.Lock()
			if c.gen == gen {
				c.pendingText = typer.Pending()
			}
			c.mu.Unlock()
			hudWarning = FocusChangedWarning
		}
	}
	if mode == ModeSingle {
		c.emitHud(lvl, hudTxt, hudWarning)
	}
	c.emitPick()
	c.emitCompare()
}

func (c *Controller) onRowUpdated(gen uint64) {
	c.mu.Lock()
	if c.gen != gen {
		c.mu.Unlock()
		return
	}
	mode := c.mode
	total := len(c.rows)
	finalCount := 0
	doneCount := 0
	firstFinalIdx := -1
	var singleText, singleErr string
	var singleState RowState
	var pendingCommit string
	for i, r := range c.rows {
		if r.State == RowFinal || r.State == RowError || r.State == RowSkip {
			doneCount++
		}
		if r.State == RowFinal {
			finalCount++
			if firstFinalIdx < 0 {
				firstFinalIdx = i
			}
		}
	}

	// Auto-advance Pick selection away from errored/skipped row when user didn't lock onto a valid Final row.
	if mode == ModePick && firstFinalIdx >= 0 && c.selected >= 0 && c.selected < total {
		curSt := c.rows[c.selected].State
		if (!c.userPicked && curSt != RowFinal) || curSt == RowError || curSt == RowSkip {
			c.selected = firstFinalIdx
		}
	}

	// If user pressed Enter / 1-9 while row was still Listen/Wait (choosePending), commit as soon as ready!
	autoCommitIdx := -1
	if mode == ModePick && c.choosePending && c.selected >= 0 && c.selected < total {
		if c.rows[c.selected].State == RowFinal {
			c.choosePending = false
			autoCommitIdx = c.selected
		} else if (c.rows[c.selected].State == RowError || c.rows[c.selected].State == RowSkip) && firstFinalIdx >= 0 {
			c.selected = firstFinalIdx
			c.choosePending = false
			autoCommitIdx = firstFinalIdx
		}
	}

	if mode == ModeSingle && total > 0 {
		singleText = c.rows[0].Text
		singleErr = c.rows[0].Err
		singleState = c.rows[0].State
		pendingCommit = c.pendingText
	}

	shouldStartJev := false
	var jevTok uint64
	var jevCandidates []CandidateRow
	if mode == ModePick && autoCommitIdx < 0 && !c.manualPicked && c.settings.JevEnabled && c.jevPick != nil {
		quorum := (total*2 + 2) / 3
		if finalCount >= quorum && !c.graceArm {
			c.graceArm = true
			c.graceTok++
			gTok := c.graceTok
			wait := c.settings.PickGrace
			c.pickTimer = time.AfterFunc(wait, func() {
				c.onPickGraceExpired(gen, gTok)
			})
		}
		if doneCount == total && finalCount > 0 && c.jevState == JevIdle {
			c.jevToken++
			jevTok = c.jevToken
			c.jevState = JevBusy
			shouldStartJev = true
			jevCandidates = append([]CandidateRow(nil), c.rows...)
		}
	}

	allDone := doneCount == total && total > 0
	backend := c.backend
	streamTyping := c.settings.StreamTyping
	toastDur := c.settings.ToastDuration
	c.mu.Unlock()

	c.emitPick()
	c.emitCompare()

	if autoCommitIdx >= 0 {
		_ = c.ChooseCandidate(context.Background(), autoCommitIdx)
		return
	}

	if mode == ModeSingle && allDone {
		if singleState == RowFinal && singleErr == "" {
			if !streamTyping && singleText != "" && backend != nil {
				_ = pasteOrTypeText(context.Background(), backend, singleText)
			}
			if pendingCommit != "" {
				c.finishToIdleKeepHud(gen)
				c.emitHudExplicit(0, pendingCommit, FocusChangedWarning, true)
				return
			}
			if strings.TrimSpace(singleText) == "" {
				c.playChimeAfterDuckRestore(audio.SoundError)
				c.finishToIdleKeepHud(gen)
				if toastDur > 0 {
					c.showTransientHudToast(gen, "", "没有识别到内容")
				} else {
					c.emitHudExplicit(0, "", "", true)
				}
				return
			}
		} else if singleErr != "" {
			c.playChimeAfterDuckRestore(audio.SoundError)
			c.finishToIdleKeepHud(gen)
			if toastDur > 0 {
				c.showTransientHudToast(gen, singleText, "识别失败: "+singleErr)
			} else {
				c.emitHudExplicit(0, singleText, singleErr, true)
			}
			return
		}
		c.finishToIdle(gen)
		return
	}

	if mode == ModePick && allDone && finalCount == 0 {
		// Every channel failed or returned empty speech: play error cue and auto-recover to ModeIdle
		// so the user never gets locked out by ErrSessionBusy!
		c.playChimeAfterDuckRestore(audio.SoundError)
		if toastDur > 0 {
			c.mu.Lock()
			if c.gen == gen {
				if c.toastTimer != nil {
					c.toastTimer.Stop()
				}
				c.toastTimer = time.AfterFunc(toastDur, func() {
					c.finishToIdle(gen)
				})
			}
			c.mu.Unlock()
		} else {
			c.finishToIdle(gen)
		}
		return
	}

	if mode == ModeCompare && allDone {
		c.finishToIdle(gen)
		return
	}

	if shouldStartJev {
		go c.runJevPick(gen, jevTok, jevCandidates)
	}
}

func (c *Controller) showTransientHudToast(gen uint64, text, errMsg string) {
	c.mu.Lock()
	dur := c.settings.ToastDuration
	if c.toastTimer != nil {
		c.toastTimer.Stop()
		c.toastTimer = nil
	}
	if dur > 0 {
		c.toastTimer = time.AfterFunc(dur, func() {
			c.mu.Lock()
			stillIdle := c.gen == gen && c.mode == ModeIdle && !c.recording && c.pendingText == ""
			c.mu.Unlock()
			if stillIdle {
				c.emitHudExplicit(0, "", "", true)
			}
		})
	}
	c.mu.Unlock()
	c.emitHudExplicit(0, text, errMsg, true)
}

func (c *Controller) onPickGraceExpired(gen, graceTok uint64) {
	c.mu.Lock()
	if c.gen != gen || c.graceTok != graceTok || c.mode != ModePick || c.manualPicked {
		c.mu.Unlock()
		return
	}
	if !c.settings.JevEnabled || c.jevPick == nil || c.jevState != JevIdle {
		c.mu.Unlock()
		return
	}
	c.jevToken++
	jevTok := c.jevToken
	c.jevState = JevBusy
	candidates := append([]CandidateRow(nil), c.rows...)
	c.mu.Unlock()

	c.emitPick()
	go c.runJevPick(gen, jevTok, candidates)
}

func (c *Controller) runJevPick(gen, jevTok uint64, candidates []CandidateRow) {
	idx, err := c.jevPick(context.Background(), candidates)
	c.mu.Lock()
	if c.gen != gen || c.jevToken != jevTok || c.manualPicked || c.mode != ModePick {
		c.mu.Unlock()
		return
	}
	if err != nil || idx < 0 || idx >= len(c.rows) || c.rows[idx].State != RowFinal {
		c.jevState = JevFailed
		c.mu.Unlock()
		c.emitPick()
		return
	}
	c.jevState = JevIdle
	c.selected = idx
	c.mu.Unlock()
	c.emitPick()
	_ = c.ChooseCandidate(context.Background(), idx)
}

func (c *Controller) onHardTimeout(gen, tok uint64) {
	c.mu.Lock()
	if c.gen != gen || c.timeoutToken != tok || c.mode == ModeIdle {
		c.mu.Unlock()
		return
	}
	hasFinal := false
	for i := range c.rows {
		if c.rows[i].State == RowFinal {
			hasFinal = true
		} else if c.rows[i].State == RowListen || c.rows[i].State == RowWait {
			c.rows[i].State = RowError
			c.rows[i].Err = "识别超时"
		}
	}
	mode := c.mode
	c.mu.Unlock()

	if mode == ModePick && hasFinal {
		c.onRowUpdated(gen)
		return
	}

	c.playChimeAfterDuckRestore(audio.SoundError)
	c.emitPick()
	c.emitCompare()
	c.finishToIdle(gen)
}

// HandlePickKey handles 1-9, Up, Down, Enter, and Escape while Pick mode is active,
// and Enter (confirm) / Escape (dismiss) when a focus-changed pending transcript is awaiting confirmation.
func (c *Controller) HandlePickKey(ctx context.Context, sp platform.Special) error {
	c.mu.Lock()
	if c.mode == ModeIdle && c.pendingText != "" {
		c.mu.Unlock()
		switch sp {
		case platform.SpecialEnter:
			return c.ConfirmPendingCommit(ctx)
		case platform.SpecialEscape:
			c.DismissPendingCommit()
			return nil
		default:
			return nil
		}
	}
	if c.mode != ModePick || len(c.rows) == 0 {
		c.mu.Unlock()
		return nil
	}
	if d, ok := sp.Digit(); ok && d >= 1 && d <= len(c.rows) {
		c.mu.Unlock()
		return c.ChooseCandidate(ctx, d-1)
	}
	switch sp {
	case platform.SpecialUp:
		c.manualPicked = true
		c.userPicked = true
		c.jevToken++
		if c.jevState == JevBusy {
			c.jevState = JevIdle
		}
		c.selected = (c.selected + len(c.rows) - 1) % len(c.rows)
		c.mu.Unlock()
		c.emitPick()
		return nil
	case platform.SpecialDown:
		c.manualPicked = true
		c.userPicked = true
		c.jevToken++
		if c.jevState == JevBusy {
			c.jevState = JevIdle
		}
		c.selected = (c.selected + 1) % len(c.rows)
		c.mu.Unlock()
		c.emitPick()
		return nil
	case platform.SpecialEnter:
		idx := c.selected
		c.mu.Unlock()
		return c.ChooseCandidate(ctx, idx)
	case platform.SpecialEscape:
		c.mu.Unlock()
		c.CancelSession()
		return nil
	default:
		c.mu.Unlock()
		return nil
	}
}

// ChooseCandidate cancels Jev, waits for finalization if the row is still listening/waiting,
// restores the foreground app (with 80ms delay), and pastes (or falls back to typing) the candidate text.
func (c *Controller) ChooseCandidate(ctx context.Context, idx int) error {
	c.mu.Lock()
	if c.mode != ModePick || idx < 0 || idx >= len(c.rows) {
		c.mu.Unlock()
		return fmt.Errorf("controller: invalid candidate index %d", idx)
	}
	c.manualPicked = true
	c.userPicked = true
	c.jevToken++
	if c.jevState == JevBusy {
		c.jevState = JevIdle
	}
	c.selected = idx
	row := c.rows[idx]

	// If user pressed 1-9 / Enter while still speaking or awaiting cloud finalization,
	// end recording immediately and auto-commit once final arrives!
	if row.State == RowListen || row.State == RowWait {
		c.choosePending = true
		wasRec := c.recording
		c.mu.Unlock()
		if wasRec {
			_ = c.StopRecording(ctx)
		} else {
			c.emitPick()
		}
		return nil
	}
	if row.State != RowFinal {
		c.mu.Unlock()
		c.emitPick()
		return nil
	}

	text := row.Text
	provID := row.ProviderID
	front := c.frontApp
	backend := c.backend
	sleep := c.sleepFn
	onChosen := c.callbacks.OnCandidateChosen
	gen := c.gen
	c.mu.Unlock()

	if onChosen != nil {
		onChosen(provID, text)
	}
	if backend != nil {
		_ = backend.RestoreFrontApp(front)
		if sleep != nil {
			sleep(FocusRestoreDelay)
		}
		if text != "" {
			if err := pasteOrTypeText(ctx, backend, text); err != nil {
				c.mu.Lock()
				if c.gen == gen {
					c.pendingText = text
				}
				c.mu.Unlock()
				c.finishToIdleKeepHud(gen)
				c.emitHudExplicit(0, text, "粘贴目标受限，可点击确认提交重试", false)
				return err
			}
		}
	}
	c.finishToIdle(gen)
	return nil
}

// CancelSession aborts capture (including prewarm capture), cancels provider sessions,
// restores volume, and returns to Idle.
func (c *Controller) CancelSession() {
	c.mu.Lock()
	wasActive := c.recording || c.phase != phaseIdle || c.mode != ModeIdle
	c.gen++
	c.jevToken++
	c.chimeGen.Add(1)
	c.recording = false
	c.stopPending = true
	c.choosePending = false
	c.phase = phaseIdle
	c.mode = ModeIdle
	c.pendingText = ""
	c.liveText = ""
	c.audioQ = nil
	c.preroll.Drain()
	c.cancelTimersLocked()
	capture := c.capture
	ducked := c.ducked
	ducker := c.ducker
	c.ducked = false
	cancel := c.sessionCn
	c.sessionCn = nil
	slots := c.sessions
	c.sessions = nil
	c.rows = nil
	if c.typer != nil {
		c.typer.Finish()
		c.typer = nil
	}
	c.mu.Unlock()

	if wasActive && capture != nil {
		_ = capture.Stop()
	}
	if ducked && ducker != nil {
		ducker.SetActive(false)
	}
	if cancel != nil {
		cancel()
	}
	for _, s := range slots {
		if s.session != nil {
			_ = s.session.Cancel()
		}
	}
	if len(slots) > 0 {
		go c.closeSlotEncoders(slots)
	}
	c.emitHudExplicit(0, "", "", true)
	c.emitPick()
}

// Shutdown cleans up the background volume ducker and any active session.
func (c *Controller) Shutdown() {
	c.CancelSession()
	if c.ducker != nil {
		c.ducker.Shutdown()
	}
}

func (c *Controller) finishToIdleKeepHud(gen uint64) {
	c.mu.Lock()
	if c.gen != gen {
		c.mu.Unlock()
		return
	}
	c.cancelTimersLocked()
	c.mode = ModeIdle
	c.phase = phaseIdle
	c.recording = false
	c.stopPending = false
	c.choosePending = false
	c.liveText = ""
	c.audioQ = nil
	slots := c.sessions
	c.sessions = nil
	c.rows = nil
	if c.sessionCn != nil {
		c.sessionCn()
		c.sessionCn = nil
	}
	c.mu.Unlock()
	if len(slots) > 0 {
		go c.closeSlotEncoders(slots)
	}
	c.emitPick()
}

func (c *Controller) finishToIdle(gen uint64) {
	c.finishToIdleKeepHud(gen)
	c.emitHudExplicit(0, "", "", true)
}

func (c *Controller) cancelTimersLocked() {
	if c.pickTimer != nil {
		c.pickTimer.Stop()
		c.pickTimer = nil
	}
	if c.hardTimer != nil {
		c.hardTimer.Stop()
		c.hardTimer = nil
	}
	if c.stopTimer != nil {
		c.stopTimer.Stop()
		c.stopTimer = nil
	}
	if c.toastTimer != nil {
		c.toastTimer.Stop()
		c.toastTimer = nil
	}
}

func (c *Controller) emitHud(level float32, text, errMsg string) {
	c.emitHudExplicit(level, text, errMsg, true)
}

func (c *Controller) emitHudExplicit(level float32, text, errMsg string, allowToast bool) {
	c.mu.Lock()
	cb := c.callbacks.OnHud
	pending := !c.recording && c.mode == ModeIdle && c.pendingText != ""
	if pending && text == "" {
		text = c.pendingText
	}
	if !allowToast {
		errMsg = ""
		text = ""
	}
	provLabel := c.settings.ActiveProviderID
	if len(c.rows) == 1 && c.rows[0].Name != "" {
		provLabel = c.rows[0].Name
	} else if len(c.rows) > 1 {
		provLabel = "多通道并发"
	}
	mode := c.mode
	if mode == ModePick || mode == ModeCompare {
		// Never display floating single-channel HUD pill on top of Pick or Compare!
		mode = ModeIdle
	}
	snap := HudSnapshot{
		Mode:           mode,
		Recording:      c.recording && mode == ModeSingle,
		StreamTyping:   c.settings.StreamTyping && mode == ModeSingle,
		ProviderLabel:  provLabel,
		PendingConfirm: pending,
		Level:          level,
		Text:           text,
		Err:            errMsg,
	}
	c.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (c *Controller) emitPick() {
	c.mu.Lock()
	cb := c.callbacks.OnPick
	var rows []CandidateRow
	if c.mode == ModePick {
		rows = make([]CandidateRow, len(c.rows))
		copy(rows, c.rows)
	}
	snap := PickSnapshot{
		Mode:      c.mode,
		Recording: c.recording && c.mode == ModePick,
		Rows:      rows,
		Selected:  c.selected,
		Jev:       c.jevState,
	}
	c.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (c *Controller) emitCompare() {
	c.mu.Lock()
	cb := c.callbacks.OnCompare
	if c.mode != ModeCompare || cb == nil {
		c.mu.Unlock()
		return
	}
	rows := make([]CandidateRow, len(c.rows))
	copy(rows, c.rows)
	c.mu.Unlock()
	cb(rows)
}
