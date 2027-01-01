// Package controller implements the decoupled VoiceKey orchestration state
// machine (Idle, Single, Pick, Compare) connecting platform hooks, microphone
// capture, isolated per-slot non-blocking Opus encoding, recognition providers,
// multi-segment continuation (ResumeSession), and Jev candidate arbitration.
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

// FocusChangeAction values control behavior when target focus or cursor changes mid-dictation.
const (
	FocusChangeConfirm = "confirm" // Default: hold text in HUD for secondary confirmation
	FocusChangeDiscard = "discard" // Discard uninjected text silently without blocking next session
	FocusChangePaste   = "paste"   // Paste directly into current window without secondary confirmation
)

// UtteranceOutcome describes the final result of one dictation session for stats/history logging.
type UtteranceOutcome struct {
	Mode       Mode
	Status     string // "committed" | "cancelled" | "discarded" | "failed"
	ErrorCode  string
	DurationMS int64
	LatencyMS  int64
	ProviderID string
	TargetApp  string
	Text       string
}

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
	PickLevelEmitInterval    = 33 * time.Millisecond
)

type capturePhase uint8

const (
	phaseIdle capturePhase = iota
	phaseLive
	phaseStopping
)

type bufferedFrame struct {
	pcm      []int16
	cloudPCM []int16
	level    float32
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
	ProviderID string   `json:"provider_id"`
	Name       string   `json:"name"`
	Text       string   `json:"text"`
	State      RowState `json:"state"`
	LatencyMS  uint64   `json:"latency_ms"`
	Err        string   `json:"err,omitempty"`
}

// HudSnapshot is pushed to the floating HUD view.
type HudSnapshot struct {
	Seq            uint64
	Mode           Mode
	Recording      bool
	Processing     bool
	StreamTyping   bool
	ProviderLabel  string
	PendingConfirm bool
	Level          float32
	Text           string
	Err            string
}

// PickSnapshot is pushed to the Pick candidate panel view.
type PickSnapshot struct {
	Seq          uint64
	Mode         Mode
	Recording    bool
	AutoStop     bool
	Level        float32
	HoldKeyLabel string
	TapKeyLabel  string
	Rows         []CandidateRow
	Selected     int
	Jev          JevState
}

// Settings holds runtime controller preferences.
type Settings struct {
	ActiveProviderID    string
	MultiProviderIDs    []string
	PickMode            bool
	PickCounts          map[string]int
	LastPick            string
	HoldKeyLabel        string
	TapKeyLabel         string
	StreamTyping        bool
	LiveTextDisabled    bool
	SilenceStopDisabled bool
	StripPunctuation        bool
	AddTrailingSpace        bool
	FocusChangeAction       string
	VoicePrivacyMode        string
	ForcePasteWithoutTarget bool
	PostSpeechSilence       time.Duration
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
		HoldKeyLabel:      "右 Alt",
		TapKeyLabel:       "右 Ctrl",
		FocusChangeAction: FocusChangeConfirm,
		VoicePrivacyMode:  audio.VoicePrivacyOff,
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
	if strings.TrimSpace(s.HoldKeyLabel) == "" {
		s.HoldKeyLabel = "右 Alt"
	}
	if strings.TrimSpace(s.TapKeyLabel) == "" {
		s.TapKeyLabel = "右 Ctrl"
	}
	switch strings.ToLower(strings.TrimSpace(s.FocusChangeAction)) {
	case FocusChangeDiscard:
		s.FocusChangeAction = FocusChangeDiscard
	case FocusChangePaste:
		s.FocusChangeAction = FocusChangePaste
	default:
		s.FocusChangeAction = FocusChangeConfirm
	}
	if strings.TrimSpace(s.VoicePrivacyMode) == "" {
		s.VoicePrivacyMode = audio.VoicePrivacyOff
	} else {
		s.VoicePrivacyMode = audio.NormalizeVoicePrivacyMode(s.VoicePrivacyMode)
	}
}

// Callbacks receive decoupled UI updates from the controller.
type Callbacks struct {
	OnHud             func(HudSnapshot)
	OnPick            func(PickSnapshot)
	OnCompare         func([]CandidateRow)
	OnChime           func(audio.SoundEvent)
	OnCandidateChosen func(providerID, text string)
	OnUtterance       func(UtteranceOutcome)
}

// slotStream isolates one provider slot's audio queue, sequence counter, Opus encoder,
// and cloud session for a single dictation segment. Each slot transitions independently
// from handshake buffering (!ready) to live streaming (ready) without waiting for slower providers.
type slotStream struct {
	gen      uint64
	segID    uint64
	slotIdx  int
	provider vktypes.Provider

	// sessMu guards pointer assignment/read of session & opusEnc (<10ns, never held across I/O).
	sessMu  sync.Mutex
	session vktypes.Session
	opusEnc SlotOpusEncoder
	// sendMu serializes Encode+PushFrame and Finish on this slot. Never acquired while holding Controller.mu.
	sendMu sync.Mutex

	asyncLive    bool
	liveCh       chan readyFrame
	liveChClosed bool
	workerDone   chan struct{}

	// Protected by Controller.mu:
	buf     []bufferedFrame
	ready   bool
	closed  bool
	nextSeq uint32
}

type readyFrame struct {
	pcm      []int16
	cloudPCM []int16
	seq      uint32
}

func (st *slotStream) closeLiveChLocked() {
	if st.liveCh != nil && !st.liveChClosed {
		st.liveChClosed = true
		close(st.liveCh)
	}
}

type sessionSlot struct {
	provider  vktypes.Provider
	rowIdx    int
	prefixRaw string
	segRaw    string
	segID     uint64
	stream    *slotStream
	done      bool
	text      string
	err       string
}

// Controller orchestrates hotkeys, capture, VAD auto-stop, providers, volume ducking, and output.
type Controller struct {
	mu             sync.Mutex
	captureMu      sync.Mutex // serializes capture.Start / capture.Stop; always acquired BEFORE mu if both are needed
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
	cloudAnon      *audio.VoiceAnonymizer

	mode              Mode
	phase             capturePhase
	prewarming        bool
	recording         bool
	stopPending       bool
	pickRestoring     bool
	committing        bool
	pendingConfirming bool
	pendingSeq        uint64
	pendingID         uint64
	autoStop          bool
	heardVoice        bool
	heardTranscript   bool
	startedAt         time.Time
	lastVoice         time.Time
	lastTranscriptAt  time.Time
	stoppedAt         time.Time
	lastPickEmit      time.Time
	ducked            bool
	asyncProviderIO   bool
	gen               uint64
	segGen            uint64
	hudSeq            uint64
	pickSeq           uint64
	timeoutToken      uint64
	jevToken          uint64
	jevState          JevState
	manualPicked      bool
	userPicked        bool
	choosePending     bool
	chimeGen          atomic.Uint64

	lastLevel   float32
	liveText    string
	lastErr     string
	preroll         *audio.PrerollRing
	typer           *platform.Typer
	pendingText     string
	pendingProvider string
	pendingApp      string
	pendingDurMS    int64
	pendingLatMS    int64
	focusDiscarded    bool
	lastTranscript    string
	lastTranscriptGen uint64
	frontApp          platform.FrontApp
	sessions    []sessionSlot
	oldStreams  []*slotStream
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
	segCt       context.Context
	segCn       context.CancelFunc
}

// Config groups dependencies for NewController.
type Config struct {
	Backend         platform.Backend
	Capture         audio.Capture
	NewOpusEncoder  OpusEncoderFactory
	OpusEncode      OpusEncodeFunc
	JevPick         JevPickFunc
	Providers       []vktypes.Provider
	Settings        Settings
	Callbacks       Callbacks
	AsyncProviderIO bool
}

// NewController constructs a ready-to-use Controller.
func NewController(cfg Config) *Controller {
	cfg.Settings.sanitize()
	c := &Controller{
		backend:         cfg.Backend,
		capture:         cfg.Capture,
		newOpusEncoder:  cfg.NewOpusEncoder,
		opusEncode:      cfg.OpusEncode,
		jevPick:         cfg.JevPick,
		providers:       make(map[string]vktypes.Provider, len(cfg.Providers)),
		settings:        cfg.Settings,
		callbacks:       cfg.Callbacks,
		asyncProviderIO: cfg.AsyncProviderIO,
		preroll:         audio.NewPrerollRing(audio.PrerollFrames),
		nowFn:           time.Now,
		sleepFn:         time.Sleep,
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

// NotifyUserNavigation informs any active Single-mode streaming Typer that the user
// pressed a physical cursor/field navigation key, halting destructive backspaces cleanly.
func (c *Controller) NotifyUserNavigation() {
	c.mu.Lock()
	var t *platform.Typer
	if c.mode == ModeSingle {
		t = c.typer
	}
	c.mu.Unlock()
	if t != nil {
		t.MarkUserNavigated()
	}
}

// Mode returns the current orchestration mode.
func (c *Controller) Mode() Mode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}

// IsStopping reports whether the controller is finalizing an in-flight utterance.
func (c *Controller) IsStopping() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.recording && c.phase == phaseStopping && c.mode != ModeIdle
}

// LastTranscript returns the most recently finalized non-empty transcript.
func (c *Controller) LastTranscript() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastTranscript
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
func (c *Controller) sessionDurationMSLocked() int64 {
	if c.startedAt.IsZero() {
		return 0
	}
	end := c.stoppedAt
	if end.IsZero() || end.Before(c.startedAt) {
		end = c.nowFn()
	}
	if end.Before(c.startedAt) {
		return 0
	}
	return end.Sub(c.startedAt).Milliseconds()
}

func frontAppLabel(f platform.FrontApp) string {
	if name := strings.TrimSpace(f.Name); name != "" {
		return name
	}
	return strings.TrimSpace(f.BundleID)
}

func (c *Controller) emitUtterance(out UtteranceOutcome) {
	c.mu.Lock()
	cb := c.callbacks.OnUtterance
	c.mu.Unlock()
	if cb != nil {
		cb(out)
	}
}

func (c *Controller) setPendingLocked(txt, prov, app string, durMS, latMS int64) {
	c.pendingSeq++
	c.pendingID = c.pendingSeq
	c.pendingText = txt
	c.pendingProvider = prov
	c.pendingApp = app
	c.pendingDurMS = durMS
	c.pendingLatMS = latMS
	c.pendingConfirming = false
}

func (c *Controller) clearPendingLocked() {
	c.pendingID = 0
	c.pendingText = ""
	c.pendingProvider = ""
	c.pendingApp = ""
	c.pendingDurMS = 0
	c.pendingLatMS = 0
	c.pendingConfirming = false
}

func (c *Controller) stopCaptureIfIdle(capture audio.Capture) {
	if capture == nil {
		return
	}
	c.captureMu.Lock()
	defer c.captureMu.Unlock()
	c.mu.Lock()
	shouldStop := !c.recording && !c.prewarming
	c.mu.Unlock()
	if shouldStop {
		_ = capture.Stop()
	}
}

func (c *Controller) ConfirmPendingCommit(ctx context.Context) error {
	c.mu.Lock()
	if c.pendingText == "" || c.pendingConfirming {
		c.mu.Unlock()
		return nil
	}
	if c.pendingID == 0 {
		c.pendingSeq++
		c.pendingID = c.pendingSeq
	}
	c.pendingConfirming = true
	pid := c.pendingID
	txt := c.pendingText
	prov := c.pendingProvider
	app := c.pendingApp
	durMS := c.pendingDurMS
	latMS := c.pendingLatMS
	backend := c.backend
	gen := c.gen
	c.mu.Unlock()

	formatted := c.formatOutputText(txt)
	if backend != nil {
		if err := pasteOrTypeText(ctx, backend, formatted); err != nil {
			c.mu.Lock()
			stillPending := c.pendingID == pid && c.pendingText == txt
			if c.pendingID == pid {
				c.pendingConfirming = false
			}
			c.mu.Unlock()
			if stillPending {
				c.emitHudIfGen(gen, 0, txt, fmt.Sprintf("%s（提交失败: %v）", FocusChangedWarning, err), true)
			}
			return err
		}
	}
	c.mu.Lock()
	if strings.TrimSpace(txt) != "" && c.lastTranscriptGen <= gen {
		c.lastTranscript = txt
		c.lastTranscriptGen = gen
	}
	if c.pendingID == pid {
		c.clearPendingLocked()
	}
	c.mu.Unlock()
	c.emitUtterance(UtteranceOutcome{
		Mode:       ModeSingle,
		Status:     "committed",
		DurationMS: durMS,
		LatencyMS:  latMS,
		ProviderID: prov,
		TargetApp:  app,
		Text:       formatted,
	})
	c.emitHudIfGen(gen, 0, "", "", true)
	return nil
}

func (c *Controller) reclaimPrewarmLocked() audio.Capture {
	if c.recording || !c.prewarming {
		return nil
	}
	c.prewarming = false
	c.preroll.Drain()
	return c.capture
}

// DismissPendingCommit explicitly discards any uninjected PendingTranscript and hides the HUD.
// Mutually exclusive with an in-flight ConfirmPendingCommit so one pending utterance emits a single terminal outcome.
func (c *Controller) DismissPendingCommit() {
	c.mu.Lock()
	if c.pendingText == "" || c.pendingConfirming {
		c.mu.Unlock()
		return
	}
	txt := c.pendingText
	prov := c.pendingProvider
	app := c.pendingApp
	durMS := c.pendingDurMS
	latMS := c.pendingLatMS
	gen := c.gen
	c.clearPendingLocked()
	stopPrewarmCap := c.reclaimPrewarmLocked()
	c.mu.Unlock()

	if stopPrewarmCap != nil {
		c.stopCaptureIfIdle(stopPrewarmCap)
	}
	c.emitUtterance(UtteranceOutcome{
		Mode:       ModeSingle,
		Status:     "discarded",
		ErrorCode:  "focus_changed",
		DurationMS: durMS,
		LatencyMS:  latMS,
		ProviderID: prov,
		TargetApp:  app,
		Text:       txt,
	})
	c.emitHudIfGen(gen, 0, "", "", true)
}

// Disarm stops any prewarm microphone capture quietly without incrementing generation,
// altering phaseStopping, or firing UI callbacks (matches VoiceKey controller.rs disarm() on HotCancel / Alt+Tab).
func (c *Controller) Disarm() {
	c.mu.Lock()
	capDev := c.reclaimPrewarmLocked()
	c.mu.Unlock()
	if capDev != nil {
		c.stopCaptureIfIdle(capDev)
	}
}

// HandleHotEvent routes a hotkey event into the controller state machine (1:1 parity with controller.rs).
func (c *Controller) HandleHotEvent(ctx context.Context, ev platform.HotEvent) error {
	switch ev.Kind {
	case platform.HotPress:
		c.Prewarm(ctx)
		return nil
	case platform.HotCancel:
		c.Disarm()
		return nil
	case platform.HotLongPress:
		c.mu.Lock()
		stoppingGen := c.gen
		inStoppingSingle := !c.recording && !c.committing && c.phase == phaseStopping && c.mode == ModeSingle
		canResume := !c.recording && !c.committing && !c.pickRestoring && !inStoppingSingle && c.pendingText == "" && !c.pendingConfirming && (c.typer == nil || !c.typer.Degraded()) && (c.mode == ModeSingle || (c.mode == ModePick && !c.allRowsFailedLocked()))
		c.mu.Unlock()
		if inStoppingSingle {
			c.cancelSessionIfGen(stoppingGen, true)
			err := c.StartSession(ctx, false)
			if err != nil {
				c.Disarm()
			}
			return err
		}
		if canResume {
			err := c.ResumeSession(ctx, false)
			if err != nil {
				c.Disarm()
			}
			return err
		}
		err := c.StartSession(ctx, false)
		if err != nil {
			c.Disarm()
		}
		return err
	case platform.HotRelease:
		// Tap-to-talk sessions are stopped by silence VAD or a second Tap; releasing
		// a modifier after >300ms must not prematurely terminate a Tap session.
		return c.stopRecordingHold(ctx)
	case platform.HotTap:
		c.mu.Lock()
		if c.mode == ModeCompare {
			c.mu.Unlock()
			return nil
		}
		if c.recording && !c.committing {
			gen := c.gen
			segID := c.segGen
			c.mu.Unlock()
			return c.stopRecordingIf(ctx, gen, segID)
		}
		stoppingGen := c.gen
		inStoppingSingle := !c.recording && !c.committing && c.phase == phaseStopping && c.mode == ModeSingle
		canResume := !c.recording && !c.committing && !c.pickRestoring && !inStoppingSingle && c.pendingText == "" && !c.pendingConfirming && (c.typer == nil || !c.typer.Degraded()) && (c.mode == ModeSingle || (c.mode == ModePick && !c.allRowsFailedLocked()))
		c.mu.Unlock()
		if inStoppingSingle {
			c.cancelSessionIfGen(stoppingGen, true)
			err := c.StartSession(ctx, true)
			if err != nil {
				c.Disarm()
			}
			return err
		}
		if canResume {
			err := c.ResumeSession(ctx, true)
			if err != nil {
				c.Disarm()
			}
			return err
		}
		err := c.StartSession(ctx, true)
		if err != nil {
			c.Disarm()
		}
		return err
	case platform.HotEscape:
		if c.Mode() != ModeIdle {
			c.CancelSession()
		} else if c.PendingTranscript() != "" {
			c.DismissPendingCommit()
		} else {
			c.Disarm()
		}
		return nil
	case platform.HotPick:
		return c.HandlePickKey(ctx, ev.Pick)
	default:
		return nil
	}
}

// onCaptureFrame is the unified microphone callback used across PREWARM and LIVE,
// guaranteeing strict per-slot FIFO frame ordering without blocking fast providers on slow handshakes.
func (c *Controller) onCaptureFrame(pcm []int16, level float32) {
	cp := make([]int16, len(pcm))
	copy(cp, pcm)

	c.mu.Lock()
	if c.phase == phaseLive && c.recording {
		gen := c.gen
		segID := c.segGen
		c.mu.Unlock()
		c.dispatchLiveFrame(gen, segID, cp, level)
		return
	}
	if c.prewarming && c.pendingText == "" && !c.pendingConfirming {
		c.preroll.Push(cp)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
}

// Prewarm starts buffering microphone audio into the 1s preroll ring and prewarms active providers
// (works in ModeIdle, when finalizing ModeSingle without overwriting phaseStopping, and when armed
// for multi-segment ResumeSession in ModePick).
func (c *Controller) Prewarm(ctx context.Context) {
	c.mu.Lock()
	if c.recording || c.committing || c.pickRestoring || c.prewarming || (c.phase != phaseIdle && c.phase != phaseStopping) || c.pendingText != "" || c.pendingConfirming {
		c.mu.Unlock()
		return
	}
	if c.mode != ModeIdle && c.mode != ModeSingle && c.mode != ModePick {
		c.mu.Unlock()
		return
	}
	c.prewarming = true
	targets := c.selectProvidersLocked(false)
	capDev := c.capture
	c.mu.Unlock()

	for _, p := range targets {
		go func(pr vktypes.Provider) {
			_ = pr.Prewarm(ctx)
		}(p)
	}
	if capDev != nil {
		c.captureMu.Lock()
		c.mu.Lock()
		stillPrewarm := c.prewarming && !c.recording
		c.mu.Unlock()
		var startErr error
		if stillPrewarm {
			startErr = capDev.Start(ctx, c.onCaptureFrame)
		}
		c.captureMu.Unlock()
		if startErr != nil {
			c.mu.Lock()
			if c.prewarming && !c.recording {
				c.prewarming = false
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
	if !c.recording && !c.committing && !c.pickRestoring && c.mode == ModePick && c.allRowsFailedLocked() {
		c.resetToIdleLocked()
	}
	if c.recording || c.committing || c.pickRestoring || c.mode != ModeIdle {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		return ErrSessionBusy
	}
	if c.pendingText != "" || c.pendingConfirming {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		return ErrPendingConfirmation
	}
	targets := c.selectProvidersLocked(false)
	if len(targets) == 0 {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		return errors.New("controller: no recognition provider configured")
	}
	mode := ModeSingle
	if c.settings.PickMode && len(targets) > 1 {
		mode = ModePick
	}
	return c.startLocked(ctx, mode, targets, autoStop)
}

// ResumeSession opens a new dictation segment while ModePick or waiting ModeSingle is open,
// appending the new segment's live partial and final transcripts onto the existing rows/text
// (1:1 parity with VoiceKey controller.rs::resume).
func (c *Controller) ResumeSession(ctx context.Context, autoStop bool) error {
	c.mu.Lock()
	if c.pendingText != "" || c.pendingConfirming {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		return ErrPendingConfirmation
	}
	if c.recording || c.committing || c.pickRestoring || (c.mode != ModePick && c.mode != ModeSingle) || len(c.sessions) == 0 {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		return ErrSessionBusy
	}
	return c.resumeLocked(ctx, autoStop)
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

func (c *Controller) collectStreamsLocked() []*slotStream {
	var list []*slotStream
	if len(c.oldStreams) > 0 {
		list = append(list, c.oldStreams...)
		c.oldStreams = nil
	}
	for i := range c.sessions {
		if c.sessions[i].stream != nil {
			c.sessions[i].stream.closed = true
			c.sessions[i].stream.ready = false
			c.sessions[i].stream.buf = nil
			c.sessions[i].stream.closeLiveChLocked()
			list = append(list, c.sessions[i].stream)
			c.sessions[i].stream = nil
		}
	}
	return list
}

func (st *slotStream) setSessionAndEncoder(sess vktypes.Session, enc SlotOpusEncoder) {
	st.sessMu.Lock()
	st.session = sess
	st.opusEnc = enc
	st.sessMu.Unlock()
}

func (st *slotStream) getSession() vktypes.Session {
	st.sessMu.Lock()
	s := st.session
	st.sessMu.Unlock()
	return s
}

func (st *slotStream) getSessionAndEncoder() (vktypes.Session, SlotOpusEncoder) {
	st.sessMu.Lock()
	s, e := st.session, st.opusEnc
	st.sessMu.Unlock()
	return s, e
}

func (st *slotStream) takeSessionAndEncoder() (vktypes.Session, SlotOpusEncoder) {
	st.sessMu.Lock()
	s, e := st.session, st.opusEnc
	st.session = nil
	st.opusEnc = nil
	st.sessMu.Unlock()
	return s, e
}

func (c *Controller) cleanupStreams(streams []*slotStream, cancelSess bool) {
	for _, st := range streams {
		if st == nil {
			continue
		}
		sess, enc := st.takeSessionAndEncoder()
		if cancelSess && sess != nil {
			_ = sess.Cancel()
		}
		if enc != nil {
			go func(slotSt *slotStream, e SlotOpusEncoder) {
				slotSt.sendMu.Lock()
				slotSt.sendMu.Unlock()
				_ = e.Close(context.Background())
			}(st, enc)
		}
	}
}

func (c *Controller) resetToIdleLocked() {
	c.cancelTimersLocked()
	c.gen++
	c.segGen++
	c.mode = ModeIdle
	c.phase = phaseIdle
	c.recording = false
	c.stopPending = false
	c.choosePending = false
	c.pickRestoring = false
	c.committing = false
	c.lastLevel = 0
	c.liveText = ""
	c.focusDiscarded = false
	if c.typer != nil {
		c.typer.Abort()
		c.typer = nil
	}
	c.sessions = nil
	c.rows = nil
	if c.segCn != nil {
		c.segCn()
		c.segCn = nil
	}
	if c.sessionCn != nil {
		c.sessionCn()
		c.sessionCn = nil
	}
}

// StartCompare begins a side-by-side multi-engine latency benchmark.
func (c *Controller) StartCompare(ctx context.Context, providerIDs []string) error {
	c.mu.Lock()
	if !c.recording && !c.committing && !c.pickRestoring && c.mode == ModePick && c.allRowsFailedLocked() {
		c.resetToIdleLocked()
	}
	if c.recording || c.committing || c.pickRestoring || c.mode != ModeIdle {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		return ErrSessionBusy
	}
	if c.pendingText != "" || c.pendingConfirming {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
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

func hasCloudProvider(targets []vktypes.Provider) bool {
	for _, p := range targets {
		if p != nil && p.Manifest().Kind != "offline" {
			return true
		}
	}
	return false
}

func makeBufferedPreroll(prerollFrames [][]int16, anon *audio.VoiceAnonymizer) []bufferedFrame {
	if len(prerollFrames) == 0 {
		return nil
	}
	out := make([]bufferedFrame, len(prerollFrames))
	for i, pf := range prerollFrames {
		lvl, _ := audio.ComputeLevelDBFS(pf)
		var cloudPCM []int16
		if anon != nil {
			cloudPCM = anon.ProcessFrame(pf)
		}
		out[i] = bufferedFrame{pcm: pf, cloudPCM: cloudPCM, level: lvl}
	}
	return out
}

func (c *Controller) startLocked(ctx context.Context, mode Mode, targets []vktypes.Provider, autoStop bool) error {
	c.cancelTimersLocked()
	prevStreams := c.collectStreamsLocked()
	c.sessions = nil

	c.gen++
	gen := c.gen
	c.segGen++
	segID := c.segGen

	c.jevToken++
	c.jevState = JevIdle
	c.manualPicked = false
	c.userPicked = false
	c.choosePending = false
	c.graceArm = false
	c.graceTok++
	c.timeoutToken++
	c.chimeGen.Add(1)

	now := c.nowFn()
	c.mode = mode
	c.phase = phaseLive
	c.prewarming = false
	c.recording = true
	c.stopPending = false
	c.committing = false
	c.autoStop = autoStop
	c.heardVoice = false
	c.heardTranscript = false
	c.startedAt = now
	c.lastVoice = now
	c.lastTranscriptAt = time.Time{}
	c.lastPickEmit = time.Time{}
	c.lastLevel = 0
	c.liveText = ""
	c.lastErr = ""
	c.focusDiscarded = false
	c.selected = 0
	c.rows = make([]CandidateRow, len(targets))
	c.sessions = make([]sessionSlot, len(targets))

	if hasCloudProvider(targets) {
		c.cloudAnon = audio.NewVoiceAnonymizer(c.settings.VoicePrivacyMode)
	} else {
		c.cloudAnon = nil
	}
	initBuf := makeBufferedPreroll(c.preroll.Drain(), c.cloudAnon)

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
	segCtx, segCancel := context.WithCancel(sessCtx)
	c.segCt = segCtx
	c.segCn = segCancel

	streams := make([]*slotStream, len(targets))
	lastPick := c.settings.LastPick
	for i, p := range targets {
		m := p.Manifest()
		c.rows[i] = CandidateRow{
			ProviderID: m.ID,
			Name:       m.Name,
			State:      RowListen,
		}
		st := &slotStream{
			gen:       gen,
			segID:     segID,
			slotIdx:   i,
			provider:  p,
			buf:       slices.Clone(initBuf),
			asyncLive: len(targets) > 1,
		}
		if st.asyncLive {
			st.liveCh = make(chan readyFrame, 256)
			st.workerDone = make(chan struct{})
		}
		streams[i] = st
		c.sessions[i] = sessionSlot{
			provider: p,
			rowIdx:   i,
			segID:    segID,
			stream:   st,
		}
		if mode == ModePick && lastPick != "" && m.ID == lastPick {
			c.selected = i
			c.userPicked = true
		}
	}

	onChime := c.callbacks.OnChime
	capture := c.capture
	opusFactory := c.newOpusEncoder
	c.mu.Unlock()

	if len(prevStreams) > 0 {
		go c.cleanupStreams(prevStreams, true)
	}

	return c.launchSegmentStreams(gen, segID, mode, segCtx, capture, opusFactory, onChime, streams, false)
}

func (c *Controller) resumeLocked(ctx context.Context, autoStop bool) error {
	c.cancelTimersLocked()
	gen := c.gen
	c.segGen++
	segID := c.segGen
	mode := c.mode

	c.timeoutToken++
	c.jevToken++
	c.jevState = JevIdle
	c.manualPicked = false
	c.choosePending = false
	c.graceArm = false
	c.graceTok++
	c.chimeGen.Add(1)

	now := c.nowFn()
	c.phase = phaseLive
	c.prewarming = false
	c.recording = true
	c.stopPending = false
	c.committing = false
	c.autoStop = autoStop
	c.heardVoice = false
	c.heardTranscript = false
	c.startedAt = now
	c.lastVoice = now
	c.lastTranscriptAt = time.Time{}
	c.lastPickEmit = time.Time{}
	c.lastLevel = 0
	c.lastErr = ""

	if c.segCn != nil {
		c.segCn()
		c.segCn = nil
	}
	parentCtx := c.sessionCt
	if parentCtx == nil || parentCtx.Err() != nil {
		sessCtx, sessCancel := context.WithCancel(ctx)
		c.sessionCt = sessCtx
		c.sessionCn = sessCancel
		parentCtx = sessCtx
	}
	segCtx, segCancel := context.WithCancel(parentCtx)
	c.segCt = segCtx
	c.segCn = segCancel

	if c.settings.VolumeDuckEnabled && c.ducker != nil {
		c.ducked = true
		c.ducker.Configure(true, c.settings.VolumeFraction)
	}

	activeProviders := make([]vktypes.Provider, 0, len(c.sessions))
	for i := range c.sessions {
		if c.rows[i].State != RowSkip && c.sessions[i].provider != nil {
			activeProviders = append(activeProviders, c.sessions[i].provider)
		}
	}
	if hasCloudProvider(activeProviders) {
		c.cloudAnon = audio.NewVoiceAnonymizer(c.settings.VoicePrivacyMode)
	} else {
		c.cloudAnon = nil
	}
	initBuf := makeBufferedPreroll(c.preroll.Drain(), c.cloudAnon)

	var prevSegStreams []*slotStream
	var streams []*slotStream
	for i := range c.sessions {
		if c.rows[i].State == RowSkip {
			continue
		}
		// Seal previous segment's text into prefixRaw; in ModeSingle with StreamTyping, align exact prefix
		// with typer.Typed() so StripPunctuation / AddTrailingSpace never triggers backspace thrashing!
		combined := c.sessions[i].prefixRaw + c.sessions[i].segRaw
		if mode == ModeSingle && i == 0 && c.typer != nil && c.typer.Typed() != "" {
			combined = c.typer.Typed()
		} else if c.sessions[i].done && c.sessions[i].text != "" {
			combined = c.sessions[i].text
		} else if combined == "" && c.sessions[i].text != "" {
			combined = c.sessions[i].text
		}
		c.sessions[i].prefixRaw = combined
		c.sessions[i].segRaw = ""
		c.sessions[i].text = combined
		c.sessions[i].err = ""
		c.sessions[i].done = false
		c.sessions[i].segID = segID
		if c.sessions[i].stream != nil {
			c.sessions[i].stream.closed = true
			c.sessions[i].stream.ready = false
			c.sessions[i].stream.buf = nil
			c.sessions[i].stream.closeLiveChLocked()
			prevSegStreams = append(prevSegStreams, c.sessions[i].stream)
		}
		st := &slotStream{
			gen:       gen,
			segID:     segID,
			slotIdx:   i,
			provider:  c.sessions[i].provider,
			buf:       slices.Clone(initBuf),
			asyncLive: len(c.sessions) > 1,
		}
		if st.asyncLive {
			st.liveCh = make(chan readyFrame, 256)
			st.workerDone = make(chan struct{})
		}
		c.sessions[i].stream = st
		streams = append(streams, st)

		c.rows[i].State = RowListen
		c.rows[i].Text = combined
		c.rows[i].Err = ""
	}
	if mode == ModeSingle && len(c.sessions) > 0 {
		c.liveText = c.sessions[0].text
	}

	onChime := c.callbacks.OnChime
	capture := c.capture
	opusFactory := c.newOpusEncoder
	curHudText := c.liveText
	if c.settings.LiveTextDisabled {
		curHudText = ""
	}
	c.mu.Unlock()

	if len(prevSegStreams) > 0 {
		go c.cleanupStreams(prevSegStreams, true)
	}
	if mode == ModeSingle && curHudText != "" {
		c.emitHudIfGen(gen, 0, curHudText, "", true)
	}
	return c.launchSegmentStreams(gen, segID, mode, segCtx, capture, opusFactory, onChime, streams, true)
}

func (c *Controller) launchSegmentStreams(
	gen, segID uint64,
	mode Mode,
	segCtx context.Context,
	capture audio.Capture,
	opusFactory OpusEncoderFactory,
	onChime func(audio.SoundEvent),
	streams []*slotStream,
	isResume bool,
) error {
	// Open microphone capture FIRST and surface hardware/permission errors immediately!
	if capture != nil {
		c.captureMu.Lock()
		c.mu.Lock()
		canOpenCap := c.gen == gen && c.segGen == segID && !c.stopPending && c.recording
		c.mu.Unlock()
		var capErr error
		if canOpenCap {
			capErr = capture.Start(segCtx, c.onCaptureFrame)
			if capErr == nil {
				c.mu.Lock()
				mustStopCap := (c.gen != gen || c.segGen != segID || c.stopPending) && !c.prewarming && !c.recording
				c.mu.Unlock()
				if mustStopCap {
					_ = capture.Stop()
				}
			}
		}
		c.captureMu.Unlock()
		if canOpenCap && capErr != nil {
			c.mu.Lock()
			if c.gen == gen && c.segGen == segID {
				errMsg := "无法打开麦克风: " + capErr.Error()
				c.lastErr = errMsg
				if isResume {
					c.recording = false
					c.phase = phaseIdle
					for i := range c.rows {
						if c.rows[i].State == RowListen {
							if c.rows[i].Text != "" {
								c.rows[i].State = RowFinal
							} else {
								c.rows[i].State = RowError
								c.rows[i].Err = errMsg
							}
						}
					}
					c.mu.Unlock()
					c.emitPickIfGen(gen)
					return capErr
				}
				ducked := c.ducked
				ducker := c.ducker
				c.ducked = false
				dead := c.collectStreamsLocked()
				c.resetToIdleLocked()
				toastGen := c.gen
				c.mu.Unlock()
				if len(dead) > 0 {
					go c.cleanupStreams(dead, true)
				}
				if ducked && ducker != nil {
					ducker.SetActive(false)
				}
				c.playChimeAfterDuckRestore(audio.SoundError)
				c.showTransientHudToast(toastGen, "", errMsg)
			} else {
				c.mu.Unlock()
			}
			return capErr
		}
	}

	if onChime != nil {
		onChime(audio.SoundStart)
	}
	if mode == ModeSingle {
		c.mu.Lock()
		txt := c.liveText
		if c.settings.LiveTextDisabled {
			txt = ""
		}
		c.mu.Unlock()
		c.emitHudIfGen(gen, 0, txt, "", true)
	} else {
		c.emitHudIfGen(gen, 0, "", "", false)
	}
	c.emitPickIfGen(gen)
	c.emitCompareIfGen(gen)

	// Dial and transition EACH provider slot independently to live streaming!
	// A prewarmed/fast provider immediately flushes its LeadSilenceMS + preroll + handshake buffer
	// and starts streaming live 20ms frames & partial transcripts without waiting for slower providers.
	zeroPCM := make([]int16, audio.FrameSamples)
	var dialWG sync.WaitGroup
	for _, st := range streams {
		dialWG.Add(1)
		go func(slotSt *slotStream) {
			defer dialWG.Done()
			c.dialAndFlushSlot(segCtx, gen, segID, slotSt, opusFactory, zeroPCM)
		}(st)
	}
	if !c.asyncProviderIO {
		dialWG.Wait()
	}
	return nil
}

func (c *Controller) dialAndFlushSlot(
	segCtx context.Context,
	gen, segID uint64,
	st *slotStream,
	opusFactory OpusEncoderFactory,
	zeroPCM []int16,
) {
	spawnedWorker := false
	defer func() {
		if !spawnedWorker && st.workerDone != nil {
			c.mu.Lock()
			st.closeLiveChLocked()
			c.mu.Unlock()
			select {
			case <-st.workerDone:
			default:
				close(st.workerDone)
			}
		}
	}()
	var slotEnc SlotOpusEncoder
	spec := st.provider.Manifest().Audio
	if spec.Codec == vktypes.CodecOpus && opusFactory != nil {
		enc, encErr := opusFactory(segCtx, spec)
		if encErr != nil {
			c.failSlotDial(gen, segID, st, fmt.Errorf("opus init: %w", encErr))
			return
		}
		slotEnc = enc
	}

	sessID := fmt.Sprintf("vk-%d-%d-%d", gen, segID, st.slotIdx)
	sess, err := st.provider.StartSession(segCtx, sessID, func(ev vktypes.TranscriptEvent) {
		c.handleTranscriptEvent(gen, segID, st.slotIdx, ev)
	})
	if err != nil {
		if slotEnc != nil {
			_ = slotEnc.Close(context.Background())
		}
		c.failSlotDial(gen, segID, st, err)
		return
	}

	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || st.closed {
		st.buf = nil
		st.closed = true
		c.mu.Unlock()
		_ = sess.Cancel()
		if slotEnc != nil {
			_ = slotEnc.Close(context.Background())
		}
		return
	}
	st.setSessionAndEncoder(sess, slotEnc)
	c.mu.Unlock()

	// Burst per-provider LeadSilenceMS (0ms artificial sleep -> zero dead startup latency!).
	leadFrames := spec.LeadSilenceMS / 20
	var curSeq uint32
	for lfIdx := 0; lfIdx < leadFrames; lfIdx++ {
		c.mu.Lock()
		aborted := c.gen != gen || c.segGen != segID || st.closed
		c.mu.Unlock()
		if aborted {
			return
		}
		curSeq++
		if !c.sendPCMToStream(segCtx, gen, segID, st, zeroPCM, zeroPCM, curSeq) {
			return
		}
	}

	// Drain this slot's preroll + handshake buffer in strict FIFO order, then flip st.ready = true
	// atomically under c.mu so subsequent 20ms live frames stream directly with zero gap or reorder!
	for {
		c.mu.Lock()
		if c.gen != gen || c.segGen != segID || st.closed {
			st.buf = nil
			st.closed = true
			c.mu.Unlock()
			return
		}
		if len(st.buf) == 0 {
			st.nextSeq = curSeq
			if c.stopPending {
				st.closed = true
				st.closeLiveChLocked()
				c.mu.Unlock()
				if segCtx.Err() != nil {
					if s := st.getSession(); s != nil {
						_ = s.Cancel()
					}
					return
				}
				finCtx, finCancel := context.WithTimeout(segCtx, 10*time.Second)
				st.sendMu.Lock()
				if finCtx.Err() == nil {
					if s := st.getSession(); s != nil {
						_ = s.Finish(finCtx)
					}
				}
				st.sendMu.Unlock()
				finCancel()
				return
			}
			st.ready = true
			async := st.asyncLive
			c.mu.Unlock()
			if async {
				spawnedWorker = true
				go func() {
					defer close(st.workerDone)
					for rf := range st.liveCh {
						if !c.sendPCMToStream(segCtx, gen, segID, st, rf.pcm, rf.cloudPCM, rf.seq) {
							return
						}
					}
				}()
			}
			return
		}
		batch := st.buf
		st.buf = nil
		c.mu.Unlock()

		for _, bf := range batch {
			if audio.IsSpeech(bf.level) {
				c.mu.Lock()
				if c.gen == gen && c.segGen == segID && c.recording {
					c.heardVoice = true
					if c.lastVoice.IsZero() {
						c.lastVoice = c.nowFn()
					}
				}
				c.mu.Unlock()
			}
			curSeq++
			if !c.sendPCMToStream(segCtx, gen, segID, st, bf.pcm, bf.cloudPCM, curSeq) {
				return
			}
		}
	}
}

func (c *Controller) failSlotDial(gen, segID uint64, st *slotStream, err error) {
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || st.slotIdx >= len(c.sessions) {
		st.buf = nil
		st.closed = true
		c.mu.Unlock()
		return
	}
	st.buf = nil
	st.closed = true
	st.ready = false
	slot := &c.sessions[st.slotIdx]
	slot.done = true
	slot.err = err.Error()
	c.rows[slot.rowIdx].State = RowError
	c.rows[slot.rowIdx].Err = slot.err
	c.lastErr = slot.err
	c.mu.Unlock()
	c.onRowUpdated(gen, segID)
}

type readyDispatch struct {
	st  *slotStream
	seq uint32
}

func (c *Controller) dispatchLiveFrame(gen, segID uint64, pcm []int16, level float32) {
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || !c.recording || c.phase != phaseLive {
		c.mu.Unlock()
		return
	}
	now := c.nowFn()
	c.lastLevel = level
	if audio.IsSpeech(level) {
		c.heardVoice = true
		c.lastVoice = now
	}
	ctx := c.segCt
	mode := c.mode
	curText := c.liveText
	if c.settings.LiveTextDisabled {
		curText = ""
	}

	var cloudPCM []int16
	if c.cloudAnon != nil {
		cloudPCM = c.cloudAnon.ProcessFrame(pcm)
	}

	var readyList []readyDispatch
	for i := range c.sessions {
		st := c.sessions[i].stream
		if st == nil || st.closed || c.sessions[i].done {
			continue
		}
		if !st.ready {
			st.buf = append(st.buf, bufferedFrame{pcm: pcm, cloudPCM: cloudPCM, level: level})
			continue
		}
		st.nextSeq++
		if st.asyncLive && !st.liveChClosed {
			select {
			case st.liveCh <- readyFrame{pcm: pcm, cloudPCM: cloudPCM, seq: st.nextSeq}:
			default:
			}
		} else if !st.asyncLive {
			readyList = append(readyList, readyDispatch{st: st, seq: st.nextSeq})
		}
	}

	emitPickLevel := false
	if mode == ModePick && (c.lastPickEmit.IsZero() || now.Sub(c.lastPickEmit) >= PickLevelEmitInterval) {
		c.lastPickEmit = now
		emitPickLevel = true
	}

	shouldAutoStop := false
	if c.autoStop && !c.settings.SilenceStopDisabled {
		if c.heardVoice {
			if now.Sub(c.lastVoice) >= c.settings.PostSpeechSilence {
				shouldAutoStop = true
			}
		} else if c.heardTranscript {
			if now.Sub(c.lastTranscriptAt) >= c.settings.PostSpeechSilence {
				shouldAutoStop = true
			}
		} else if now.Sub(c.startedAt) >= c.settings.NoSpeechTimeout {
			shouldAutoStop = true
		}
	}
	c.mu.Unlock()

	// Emit UI waveform level IMMEDIATELY before any provider PushFrame I/O!
	if mode == ModeSingle {
		c.emitHudIfGen(gen, level, curText, "", true)
	} else if emitPickLevel {
		c.emitPickIfGen(gen)
	}

	for _, item := range readyList {
		c.sendPCMToStream(ctx, gen, segID, item.st, pcm, cloudPCM, item.seq)
	}

	if shouldAutoStop {
		_ = c.stopRecordingIf(ctx, gen, segID)
	}
}

func (c *Controller) sendPCMToStream(ctx context.Context, gen, segID uint64, st *slotStream, pcm, cloudPCM []int16, seq uint32) bool {
	manifest := st.provider.Manifest()
	spec := manifest.Audio
	src := pcm
	if manifest.Kind != "offline" && len(cloudPCM) > 0 {
		src = cloudPCM
	}
	pcmCopy := make([]int16, len(src))
	copy(pcmCopy, src)

	frame := vktypes.EncodedFrame{
		Seq:   seq,
		PCM16: pcmCopy,
	}

	st.sendMu.Lock()
	sess, enc := st.getSessionAndEncoder()
	if sess == nil {
		st.sendMu.Unlock()
		return false
	}

	var sendErr error
	if spec.Codec == vktypes.CodecOpus {
		if enc != nil {
			data, finalRange, err := enc.Encode(ctx, pcmCopy)
			if err != nil {
				sendErr = fmt.Errorf("opus encode: %w", err)
			} else {
				frame.RawBytes = data
				frame.FinalRange = finalRange
			}
		} else if c.opusEncode != nil {
			data, finalRange, err := c.opusEncode(ctx, spec, pcmCopy)
			if err != nil {
				sendErr = fmt.Errorf("opus encode: %w", err)
			} else {
				frame.RawBytes = data
				frame.FinalRange = finalRange
			}
		} else {
			sendErr = errors.New("opus encoder unavailable")
		}
	} else {
		frame.RawBytes = pcm16ToBytes(pcmCopy)
	}

	if sendErr == nil {
		sendErr = sess.PushFrame(ctx, frame)
	}
	st.sendMu.Unlock()

	if sendErr != nil {
		c.failProviderSlot(gen, segID, st, sendErr)
		return false
	}
	return true
}

func (c *Controller) failProviderSlot(gen, segID uint64, st *slotStream, err error) {
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || st.slotIdx < 0 || st.slotIdx >= len(c.sessions) {
		st.closed = true
		st.ready = false
		st.buf = nil
		c.mu.Unlock()
		return
	}
	st.closed = true
	st.ready = false
	st.buf = nil
	if c.sessions[st.slotIdx].done {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	if sess := st.getSession(); sess != nil {
		_ = sess.Cancel()
	}
	c.handleTranscriptEvent(gen, segID, st.slotIdx, vktypes.TranscriptEvent{
		ProviderID: st.provider.Manifest().ID,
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

// StopRecording ends capture, restores volume, finishes active provider sessions, and
// arms the 15s post-stop hard recognition timeout.
func (c *Controller) StopRecording(ctx context.Context) error {
	return c.stopRecordingIf(ctx, 0, 0)
}

func (c *Controller) stopRecordingHold(ctx context.Context) error {
	c.mu.Lock()
	if !c.recording {
		stopPrewarmCap := c.reclaimPrewarmLocked()
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		return nil
	}
	if c.committing || c.autoStop || c.mode == ModeCompare {
		c.mu.Unlock()
		return nil
	}
	return c.stopRecordingLocked(ctx)
}

func (c *Controller) stopRecordingIf(ctx context.Context, expectedGen, expectedSegID uint64) error {
	c.mu.Lock()
	if !c.recording || c.committing {
		c.mu.Unlock()
		return nil
	}
	if (expectedGen != 0 && c.gen != expectedGen) || (expectedSegID != 0 && c.segGen != expectedSegID) {
		c.mu.Unlock()
		return nil
	}
	return c.stopRecordingLocked(ctx)
}

func (c *Controller) stopRecordingLocked(ctx context.Context) error {
	c.recording = false
	c.stopPending = true
	c.phase = phaseStopping
	c.lastLevel = 0
	c.stoppedAt = c.nowFn()
	gen := c.gen
	segID := c.segGen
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
	finishCtx := c.segCt
	if finishCtx == nil {
		finishCtx = ctx
	}

	var readyStreams []*slotStream
	for i := range c.sessions {
		st := c.sessions[i].stream
		if st != nil && st.ready && !st.closed && !c.sessions[i].done {
			st.ready = false
			st.closed = true
			st.closeLiveChLocked()
			readyStreams = append(readyStreams, st)
		}
	}

	for i := range c.rows {
		if c.rows[i].State == RowListen {
			c.rows[i].State = RowWait
		}
	}
	c.hardTimer = time.AfterFunc(postStop, func() {
		c.onHardTimeout(gen, segID, tok)
	})
	asyncIO := c.asyncProviderIO
	c.mu.Unlock()

	c.stopCaptureIfIdle(capture)
	if ducked && ducker != nil {
		ducker.SetActive(false)
	}
	c.playChimeAfterDuckRestore(audio.SoundProcessing)

	if mode == ModeSingle {
		c.emitHudIfGen(gen, 0, curText, "", true)
	}
	c.emitPickIfGen(gen)
	c.emitCompareIfGen(gen)

	for _, st := range readyStreams {
		if asyncIO {
			go c.finishStream(gen, segID, finishCtx, ctx, st)
		} else {
			c.finishStream(gen, segID, finishCtx, ctx, st)
		}
	}
	return nil
}

func (c *Controller) finishStream(gen, segID uint64, finishCtx, callerCtx context.Context, st *slotStream) {
	if st.workerDone != nil {
		select {
		case <-st.workerDone:
		case <-finishCtx.Done():
			return
		case <-callerCtx.Done():
			return
		}
	}
	if finishCtx.Err() != nil {
		return
	}
	c.mu.Lock()
	stillValid := c.gen == gen && c.segGen == segID
	c.mu.Unlock()
	if !stillValid {
		return
	}
	st.sendMu.Lock()
	if finishCtx.Err() == nil {
		if s := st.getSession(); s != nil {
			_ = s.Finish(finishCtx)
		}
	}
	st.sendMu.Unlock()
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

func (c *Controller) handleTranscriptEvent(gen, segID uint64, slotIdx int, ev vktypes.TranscriptEvent) {
	c.mu.Lock()
	if c.gen != gen || slotIdx < 0 || slotIdx >= len(c.sessions) {
		c.mu.Unlock()
		return
	}
	slot := &c.sessions[slotIdx]
	if slot.done || slot.segID != segID {
		c.mu.Unlock()
		return
	}
	row := &c.rows[slot.rowIdx]

	if ev.Type == vktypes.EventError || ev.Type == vktypes.EventAuthExpired {
		msg := ev.Message
		if msg == "" {
			msg = string(ev.Type)
		}
		slot.done = true
		if slot.stream != nil && slot.stream.segID == segID {
			slot.stream.closed = true
			slot.stream.ready = false
		}
		if ev.LatencyMS > 0 {
			row.LatencyMS = uint64(ev.LatencyMS)
		}
		// Match orig-voicekey Segments::done: if previous segments already produced text,
		// preserve the accumulated text as usable Final rather than wiping earlier sentences!
		if preserved := c.formatOutputTextLocked(slot.prefixRaw + slot.segRaw); strings.TrimSpace(preserved) != "" && c.mode == ModePick {
			slot.text = preserved
			row.Text = preserved
			row.State = RowFinal
			row.Err = ""
		} else {
			slot.err = msg
			row.State = RowError
			row.Err = slot.err
			c.lastErr = slot.err
		}
		c.mu.Unlock()
		c.onRowUpdated(gen, segID)
		return
	}

	if ev.Type == vktypes.EventFinal {
		mode := c.mode
		typer := c.typer
		if ev.Text != "" {
			slot.segRaw = ev.Text
		} else if !(mode == ModeSingle && typer != nil && slot.segRaw != "") {
			slot.segRaw = ""
		}

		slot.done = true
		if slot.stream != nil && slot.stream.segID == segID {
			slot.stream.closed = true
			slot.stream.ready = false
		}
		if ev.LatencyMS > 0 {
			row.LatencyMS = uint64(ev.LatencyMS)
		}
		combinedRaw := slot.prefixRaw + slot.segRaw
		if ev.Text == "" && mode == ModeSingle && typer != nil && strings.TrimSpace(combinedRaw) == "" {
			if typed := typer.Typed(); typed != "" {
				combinedRaw = typed
			}
		}
		text := c.formatOutputTextLocked(combinedRaw)
		slot.text = text
		row.Text = text

		if strings.TrimSpace(text) == "" && (mode == ModePick || mode == ModeCompare) {
			row.State = RowError
			row.Err = "没有识别到内容"
			slot.err = row.Err
		} else {
			row.State = RowFinal
			row.Err = ""
		}
		if mode == ModeSingle && slotIdx == 0 {
			c.liveText = text
		}
		c.mu.Unlock()

		// Defer final streaming Typer convergence and non-streaming paste to onRowUpdated's
		// atomic terminal settlement so CancelSession vs Final always has a single winner.
		c.onRowUpdated(gen, segID)
		return
	}

	// Partial transcript update (appended onto any prior multi-segment prefixRaw).
	// Track transcript progress separately from acoustic voice activity so post-speech
	// interim revisions never extend the acoustic silence auto-stop timer.
	if c.recording && c.phase == phaseLive && ev.Text != "" && ev.Text != slot.segRaw {
		c.heardTranscript = true
		c.lastTranscriptAt = c.nowFn()
	}

	// In single-channel mode after recording stops, freeze HUD preview and target editor:
	// cache the latest non-empty interim text internally and converge exactly once on Final.
	if c.mode == ModeSingle && (!c.recording || c.phase == phaseStopping || c.stopPending) {
		if ev.Text != "" {
			slot.segRaw = ev.Text
			fullPartial := slot.prefixRaw + slot.segRaw
			slot.text = fullPartial
			row.Text = fullPartial
		}
		if ev.LatencyMS > 0 && row.LatencyMS == 0 {
			row.LatencyMS = uint64(ev.LatencyMS)
		}
		c.mu.Unlock()
		return
	}

	slot.segRaw = ev.Text
	fullPartial := slot.prefixRaw + slot.segRaw
	slot.text = fullPartial
	row.Text = fullPartial
	if ev.LatencyMS > 0 && row.LatencyMS == 0 {
		row.LatencyMS = uint64(ev.LatencyMS)
	}
	if slotIdx == 0 {
		c.liveText = fullPartial
	}
	lvl := c.lastLevel
	hudTxt := fullPartial
	if c.settings.LiveTextDisabled {
		hudTxt = ""
	}
	typer := c.typer
	mode := c.mode
	c.mu.Unlock()

	var hudWarning string
	if mode == ModeSingle && typer != nil {
		if uerr := typer.Update(fullPartial); errors.Is(uerr, platform.ErrTargetFocusChanged) || typer.Degraded() {
			c.mu.Lock()
			focusAct := c.settings.FocusChangeAction
			if c.gen == gen && c.segGen == segID && c.mode == ModeSingle {
				switch focusAct {
				case FocusChangeDiscard:
					c.pendingText = ""
					c.focusDiscarded = true
				case FocusChangePaste:
					c.pendingText = ""
				default:
					c.pendingText = typer.Pending()
					hudWarning = FocusChangedWarning
				}
			}
			c.mu.Unlock()
		}
	}
	if mode == ModeSingle {
		c.emitHudIfGen(gen, lvl, hudTxt, hudWarning, true)
	}
	c.emitPickIfGen(gen)
	c.emitCompareIfGen(gen)
}

func (c *Controller) onRowUpdated(gen, segID uint64) {
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || c.mode == ModeIdle || c.committing {
		c.mu.Unlock()
		return
	}
	mode := c.mode
	total := len(c.rows)
	finalCount := 0
	doneCount := 0
	firstFinalIdx := -1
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

	shouldStartJev := false
	var jevTok uint64
	var jevCandidates []CandidateRow
	if mode == ModePick && !c.recording && autoCommitIdx < 0 && !c.manualPicked && c.settings.JevEnabled && c.jevPick != nil {
		quorum := (total*2 + 2) / 3
		if finalCount >= quorum && !c.graceArm {
			c.graceArm = true
			c.graceTok++
			gTok := c.graceTok
			wait := c.settings.PickGrace
			c.pickTimer = time.AfterFunc(wait, func() {
				c.onPickGraceExpired(gen, segID, gTok)
			})
		}
		if doneCount == total && finalCount > 0 && c.jevState == JevIdle {
			if finalCount == 1 && firstFinalIdx >= 0 {
				autoCommitIdx = firstFinalIdx
			} else {
				c.timeoutToken++
				c.jevToken++
				jevTok = c.jevToken
				c.jevState = JevBusy
				shouldStartJev = true
				jevCandidates = append([]CandidateRow(nil), c.rows...)
			}
		}
	}

	allDone := !c.recording && doneCount == total && total > 0
	// In ModeSingle without active recording (e.g. provider emitted Final directly during tests), also allow completion:
	if mode == ModeSingle && doneCount == total && total > 0 {
		allDone = true
	}
	toastDur := c.settings.ToastDuration
	c.mu.Unlock()

	c.emitPickIfGen(gen)
	c.emitCompareIfGen(gen)

	if autoCommitIdx >= 0 {
		_ = c.chooseCandidateForGen(context.Background(), gen, autoCommitIdx)
		return
	}

	if mode == ModeSingle && allDone {
		// Phase A: Atomically claim exclusive commit ownership while KEEPING c.mode == ModeSingle.
		// If CancelSession won during OnPick/OnCompare above, c.gen/c.segGen/c.mode no longer match
		// and we abort cleanly with zero side effects. While c.committing is true, no new session
		// can start and CancelSession cannot emit a conflicting second terminal outcome.
		c.mu.Lock()
		if c.gen != gen || c.segGen != segID || c.mode != ModeSingle || c.committing || len(c.rows) == 0 {
			c.mu.Unlock()
			return
		}
		singleText := c.rows[0].Text
		singleErr := c.rows[0].Err
		singleProvider := c.rows[0].ProviderID
		singleLatMS := int64(c.rows[0].LatencyMS)
		singleState := c.rows[0].State
		sessDurMS := c.sessionDurationMSLocked()
		frontApp := c.frontApp
		targetApp := frontAppLabel(frontApp)
		backend := c.backend
		streamTyping := c.settings.StreamTyping
		focusAct := c.settings.FocusChangeAction
		forcePaste := c.settings.ForcePasteWithoutTarget
		toastDur = c.settings.ToastDuration
		typer, eff := c.beginCommitLocked(false)
		c.mu.Unlock()

		// Phase B: Run old capture/ducking/stream cleanup AND target focus check + write exclusively
		// while c.committing == true and BEFORE publishing ModeIdle, so no new recording can enter
		// the commit window and old cleanup can never touch a new recording.
		c.runSettleEffects(eff)

		completeCommit := func(setLast bool, lastTxt string, holdPending bool, pendingTxt string) uint64 {
			c.mu.Lock()
			settledGen, stopPrewarmCap := c.finishCommitLocked(setLast, lastTxt, holdPending, pendingTxt, singleProvider, targetApp, sessDurMS, singleLatMS)
			c.mu.Unlock()
			if stopPrewarmCap != nil {
				c.stopCaptureIfIdle(stopPrewarmCap)
			}
			return settledGen
		}

		if singleState == RowFinal && singleErr == "" {
			if strings.TrimSpace(singleText) == "" {
				if typer != nil {
					typer.Finish()
				}
				settledGen := completeCommit(false, "", false, "")
				c.emitUtterance(UtteranceOutcome{
					Mode:       ModeSingle,
					Status:     "failed",
					ErrorCode:  "empty_transcript",
					DurationMS: sessDurMS,
					LatencyMS:  singleLatMS,
					ProviderID: singleProvider,
					TargetApp:  targetApp,
				})
				c.playChimeAfterDuckRestore(audio.SoundError)
				c.emitPickIfGen(settledGen)
				if toastDur > 0 {
					c.showTransientHudToast(settledGen, "", "没有识别到内容")
				} else {
					c.emitHudIfGen(settledGen, 0, "", "", true)
				}
				return
			}

			if streamTyping && typer != nil {
				uerr := typer.Update(singleText)
				degraded := errors.Is(uerr, platform.ErrTargetFocusChanged) || typer.Degraded()
				pending := typer.Pending()
				typer.Finish()
				if degraded {
					if pending == "" {
						pending = singleText
					}
					switch focusAct {
					case FocusChangeDiscard:
						settledGen := completeCommit(false, "", false, "")
						c.emitUtterance(UtteranceOutcome{
							Mode:       ModeSingle,
							Status:     "discarded",
							ErrorCode:  "focus_changed",
							DurationMS: sessDurMS,
							LatencyMS:  singleLatMS,
							ProviderID: singleProvider,
							TargetApp:  targetApp,
							Text:       singleText,
						})
						c.emitPickIfGen(settledGen)
						c.emitHudIfGen(settledGen, 0, "", "", true)
						return
					case FocusChangePaste:
						if backend != nil {
							if perr := pasteOrTypeText(context.Background(), backend, pending); perr != nil {
								settledGen := completeCommit(true, singleText, true, pending)
								c.playChimeAfterDuckRestore(audio.SoundError)
								c.emitPickIfGen(settledGen)
								c.emitHudIfGen(settledGen, 0, pending, fmt.Sprintf("粘贴受限：%v", perr), true)
								return
							}
						}
					default: // FocusChangeConfirm
						settledGen := completeCommit(true, singleText, true, pending)
						c.emitPickIfGen(settledGen)
						c.emitHudIfGen(settledGen, 0, pending, FocusChangedWarning, true)
						return
					}
				} else if uerr != nil {
					settledGen := completeCommit(true, singleText, true, singleText)
					c.playChimeAfterDuckRestore(audio.SoundError)
					c.emitPickIfGen(settledGen)
					c.emitHudIfGen(settledGen, 0, singleText, fmt.Sprintf("粘贴受限：%v", uerr), true)
					return
				}
			} else {
				if typer != nil {
					typer.Finish()
				}
				if !streamTyping && backend != nil {
					// Check target focus immediately before pasting, with zero intervening Idle callbacks.
					if !forcePaste && frontApp.Valid() && !frontApp.SameTarget(backend.FrontApplication()) {
						settledGen := completeCommit(true, singleText, true, singleText)
						c.emitPickIfGen(settledGen)
						c.emitHudIfGen(settledGen, 0, singleText, FocusChangedWarning, true)
						return
					}
					if err := pasteOrTypeText(context.Background(), backend, singleText); err != nil {
						settledGen := completeCommit(true, singleText, true, singleText)
						c.playChimeAfterDuckRestore(audio.SoundError)
						c.emitPickIfGen(settledGen)
						c.emitHudIfGen(settledGen, 0, singleText, fmt.Sprintf("粘贴受限：%v", err), true)
						return
					}
				}
			}

			// Phase C: Write completed -> publish Idle, outcome, Pick & HUD.
			settledGen := completeCommit(true, singleText, false, "")
			c.emitUtterance(UtteranceOutcome{
				Mode:       ModeSingle,
				Status:     "committed",
				DurationMS: sessDurMS,
				LatencyMS:  singleLatMS,
				ProviderID: singleProvider,
				TargetApp:  targetApp,
				Text:       singleText,
			})
			c.emitPickIfGen(settledGen)
			c.emitHudIfGen(settledGen, 0, "", "", true)
			return
		}

		if typer != nil {
			typer.Finish()
		}
		if singleErr != "" {
			settledGen := completeCommit(false, "", false, "")
			c.emitUtterance(UtteranceOutcome{
				Mode:       ModeSingle,
				Status:     "failed",
				ErrorCode:  singleErr,
				DurationMS: sessDurMS,
				LatencyMS:  singleLatMS,
				ProviderID: singleProvider,
				TargetApp:  targetApp,
				Text:       singleText,
			})
			c.playChimeAfterDuckRestore(audio.SoundError)
			c.emitPickIfGen(settledGen)
			if toastDur > 0 {
				c.showTransientHudToast(settledGen, singleText, "识别失败: "+singleErr)
			} else {
				c.emitHudIfGen(settledGen, 0, singleText, singleErr, true)
			}
			return
		}
		settledGen := completeCommit(false, "", false, "")
		c.emitPickIfGen(settledGen)
		c.emitHudIfGen(settledGen, 0, "", "", true)
		return
	}

	if mode == ModePick && allDone && finalCount == 0 {
		c.mu.Lock()
		stillSame := c.gen == gen && c.segGen == segID && c.mode == ModePick && !c.committing
		if stillSame && toastDur > 0 {
			if c.toastTimer != nil {
				c.toastTimer.Stop()
			}
			c.toastTimer = time.AfterFunc(toastDur, func() {
				c.finishToIdle(gen)
			})
		}
		c.mu.Unlock()
		if !stillSame {
			return
		}
		c.playChimeAfterDuckRestore(audio.SoundError)
		if toastDur <= 0 {
			c.finishToIdle(gen)
		}
		return
	}

	if mode == ModeCompare && allDone {
		c.finishToIdle(gen)
		return
	}

	if shouldStartJev {
		go c.runJevPick(gen, segID, jevTok, jevCandidates)
	}
}

func (c *Controller) showTransientHudToast(gen uint64, text, errMsg string) {
	c.mu.Lock()
	if c.gen != gen {
		c.mu.Unlock()
		return
	}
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
				c.emitHudIfGen(gen, 0, "", "", true)
			}
		})
	}
	c.mu.Unlock()
	c.emitHudIfGen(gen, 0, text, errMsg, true)
}

func (c *Controller) onPickGraceExpired(gen, segID, graceTok uint64) {
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || c.graceTok != graceTok || c.mode != ModePick || c.recording || c.manualPicked || c.committing || c.pickRestoring {
		c.mu.Unlock()
		return
	}
	if !c.settings.JevEnabled || c.jevPick == nil || c.jevState != JevIdle {
		c.mu.Unlock()
		return
	}
	c.timeoutToken++
	c.jevToken++
	jevTok := c.jevToken
	c.jevState = JevBusy
	candidates := append([]CandidateRow(nil), c.rows...)
	c.mu.Unlock()

	c.emitPickIfGen(gen)
	go c.runJevPick(gen, segID, jevTok, candidates)
}

func (c *Controller) runJevPick(gen, segID, jevTok uint64, candidates []CandidateRow) {
	idx, err := c.jevPick(context.Background(), candidates)
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || c.jevToken != jevTok || c.manualPicked || c.committing || c.pickRestoring || c.mode != ModePick {
		c.mu.Unlock()
		return
	}
	if err != nil || idx < 0 || idx >= len(c.rows) || c.rows[idx].State != RowFinal {
		c.jevState = JevFailed
		c.mu.Unlock()
		c.emitPickIfGen(gen)
		return
	}
	c.jevState = JevIdle
	c.selected = idx
	c.mu.Unlock()
	c.emitPickIfGen(gen)
	_ = c.chooseCandidateForGen(context.Background(), gen, idx)
}

func (c *Controller) onHardTimeout(gen, segID, tok uint64) {
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || c.timeoutToken != tok || c.mode == ModeIdle || c.committing || c.pickRestoring {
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
	if mode == ModePick && hasFinal {
		c.mu.Unlock()
		c.onRowUpdated(gen, segID)
		return
	}

	singleText := c.liveText
	var provID string
	if len(c.rows) > 0 {
		provID = c.rows[0].ProviderID
	} else {
		provID = c.settings.ActiveProviderID
	}
	durMS := c.sessionDurationMSLocked()
	targetApp := frontAppLabel(c.frontApp)
	toastDur := c.settings.ToastDuration
	var compareRows []CandidateRow
	if mode == ModeCompare {
		compareRows = append([]CandidateRow(nil), c.rows...)
	}
	_, eff := c.beginCommitLocked(true)
	c.mu.Unlock()

	c.runSettleEffects(eff)
	c.mu.Lock()
	settledGen, stopPrewarmCap := c.finishCommitLocked(false, "", false, "", "", "", 0, 0)
	c.mu.Unlock()
	if stopPrewarmCap != nil {
		c.stopCaptureIfIdle(stopPrewarmCap)
	}
	c.playChimeAfterDuckRestore(audio.SoundError)
	if len(compareRows) > 0 {
		c.mu.Lock()
		cb := c.callbacks.OnCompare
		c.mu.Unlock()
		if cb != nil {
			cb(compareRows)
		}
	}
	c.emitPickIfGen(settledGen)
	if mode == ModeSingle {
		c.emitUtterance(UtteranceOutcome{
			Mode:       ModeSingle,
			Status:     "failed",
			ErrorCode:  "timeout",
			DurationMS: durMS,
			ProviderID: provID,
			TargetApp:  targetApp,
			Text:       singleText,
		})
		if toastDur > 0 {
			c.showTransientHudToast(settledGen, singleText, "识别超时")
		} else {
			c.emitHudIfGen(settledGen, 0, singleText, "识别超时", true)
		}
		return
	}
	c.emitHudIfGen(settledGen, 0, "", "", true)
}

func (c *Controller) takeManualLocked() {
	c.manualPicked = true
	c.userPicked = true
	c.jevToken++
	if c.jevState == JevBusy {
		c.jevState = JevIdle
	}
}

// HandlePickKey handles 1-9 (select if unselected, commit if already selected — 1:1 with VoiceKey),
// Tab/Up/Down, Enter, and Escape while Pick mode is active, and Enter/Escape when a focus-changed
// pending transcript is awaiting confirmation.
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
	if c.committing || c.pickRestoring {
		c.mu.Unlock()
		if sp == platform.SpecialEscape {
			c.CancelSession()
		}
		return nil
	}
	if d, ok := sp.Digit(); ok && d >= 1 && d <= len(c.rows) {
		idx := d - 1
		c.takeManualLocked()
		if c.selected == idx {
			c.mu.Unlock()
			return c.ChooseCandidate(ctx, idx)
		}
		c.selected = idx
		c.mu.Unlock()
		c.emitPick()
		return nil
	}
	switch sp {
	case platform.SpecialUp:
		c.takeManualLocked()
		c.selected = (c.selected + len(c.rows) - 1) % len(c.rows)
		c.mu.Unlock()
		c.emitPick()
		return nil
	case platform.SpecialDown, platform.SpecialTab:
		c.takeManualLocked()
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
	return c.chooseCandidateForGen(ctx, 0, idx)
}

func (c *Controller) chooseCandidateForGen(ctx context.Context, expectedGen uint64, idx int) error {
	c.mu.Lock()
	if (expectedGen != 0 && c.gen != expectedGen) || c.mode != ModePick || c.committing || c.pickRestoring || idx < 0 || idx >= len(c.rows) {
		c.mu.Unlock()
		if expectedGen != 0 {
			return nil
		}
		return fmt.Errorf("controller: invalid candidate index %d", idx)
	}
	c.takeManualLocked()
	c.selected = idx
	row := c.rows[idx]

	if row.State == RowListen || row.State == RowWait {
		c.choosePending = true
		wasRec := c.recording
		gen := c.gen
		segID := c.segGen
		c.mu.Unlock()
		if wasRec {
			_ = c.stopRecordingIf(ctx, gen, segID)
		} else {
			c.emitPickIfGen(gen)
		}
		return nil
	}
	if row.State != RowFinal {
		gen := c.gen
		c.mu.Unlock()
		c.emitPickIfGen(gen)
		return nil
	}

	c.pickRestoring = true
	text := row.Text
	provID := row.ProviderID
	latMS := int64(row.LatencyMS)
	durMS := c.sessionDurationMSLocked()
	front := c.frontApp
	appName := frontAppLabel(front)
	backend := c.backend
	sleep := c.sleepFn
	onChosen := c.callbacks.OnCandidateChosen
	gen := c.gen
	segID := c.segGen
	c.mu.Unlock()

	var restoreErr error
	if backend != nil {
		restoreErr = backend.RestoreFrontApp(front)
		if sleep != nil {
			sleep(FocusRestoreDelay)
		}
	}

	// Phase A: Atomic single-winner claim after focus-restore delay.
	// Keep c.mode == ModePick with c.committing == true until paste finishes so no new session
	// can enter before paste completes and CancelSession cannot emit a conflicting outcome.
	c.mu.Lock()
	if c.gen != gen || c.segGen != segID || c.mode != ModePick || !c.pickRestoring || c.committing {
		c.mu.Unlock()
		return nil
	}
	forcePaste := c.settings.ForcePasteWithoutTarget
	c.pickRestoring = false
	_, eff := c.beginCommitLocked(true)
	c.mu.Unlock()

	// Phase B: Cleanup old resources & verify target before paste (respecting ForcePasteWithoutTarget).
	c.runSettleEffects(eff)

	targetMismatch := func() bool {
		if forcePaste || backend == nil || !front.Valid() {
			return false
		}
		if restoreErr != nil {
			return true
		}
		return !front.SameTarget(backend.FrontApplication())
	}

	if backend != nil && text != "" && targetMismatch() {
		c.mu.Lock()
		settledGen, stopPrewarmCap := c.finishCommitLocked(true, text, true, text, provID, appName, durMS, latMS)
		c.mu.Unlock()
		if stopPrewarmCap != nil {
			c.stopCaptureIfIdle(stopPrewarmCap)
		}
		c.emitPickIfGen(settledGen)
		c.emitHudIfGen(settledGen, 0, text, FocusChangedWarning, true)
		return nil
	}

	if onChosen != nil {
		onChosen(provID, text)
	}
	if backend != nil && text != "" {
		// Re-check right before injection in case focus changed during OnCandidateChosen.
		if targetMismatch() {
			c.mu.Lock()
			settledGen, stopPrewarmCap := c.finishCommitLocked(true, text, true, text, provID, appName, durMS, latMS)
			c.mu.Unlock()
			if stopPrewarmCap != nil {
				c.stopCaptureIfIdle(stopPrewarmCap)
			}
			c.emitPickIfGen(settledGen)
			c.emitHudIfGen(settledGen, 0, text, FocusChangedWarning, true)
			return nil
		}
		if err := pasteOrTypeText(ctx, backend, text); err != nil {
			c.mu.Lock()
			settledGen, stopPrewarmCap := c.finishCommitLocked(true, text, true, text, provID, appName, durMS, latMS)
			c.mu.Unlock()
			if stopPrewarmCap != nil {
				c.stopCaptureIfIdle(stopPrewarmCap)
			}
			c.playChimeAfterDuckRestore(audio.SoundError)
			c.emitPickIfGen(settledGen)
			c.emitHudIfGen(settledGen, 0, text, "粘贴目标受限，可点击确认提交重试", true)
			return err
		}
	}

	// Phase C: Paste succeeded -> transition to Idle and publish outcome/Pick/HUD.
	c.mu.Lock()
	settledGen, stopPrewarmCap := c.finishCommitLocked(strings.TrimSpace(text) != "", text, false, "", provID, appName, durMS, latMS)
	c.mu.Unlock()
	if stopPrewarmCap != nil {
		c.stopCaptureIfIdle(stopPrewarmCap)
	}

	if strings.TrimSpace(text) != "" {
		c.emitUtterance(UtteranceOutcome{
			Mode:       ModePick,
			Status:     "committed",
			DurationMS: durMS,
			LatencyMS:  latMS,
			ProviderID: provID,
			TargetApp:  appName,
			Text:       text,
		})
	}
	c.emitPickIfGen(settledGen)
	c.emitHudIfGen(settledGen, 0, "", "", true)
	return nil
}

type cancelEffects struct {
	noop          bool
	postGen       uint64
	stopCapture   bool
	capture       audio.Capture
	ducked        bool
	ducker        *platform.OutputVolumeDucker
	segCancel     context.CancelFunc
	sessionCancel context.CancelFunc
	streams       []*slotStream
	typer         *platform.Typer
	emitCancel    bool
	outcome       UtteranceOutcome
}

func (c *Controller) cancelLocked(keepPreroll bool) cancelEffects {
	if c.committing {
		// Commit already won the atomic single-winner race and is completing its write;
		// do not prematurely release ModeIdle or emit a duplicate cancelled outcome.
		return cancelEffects{noop: true}
	}
	wasActive := c.recording || c.phase != phaseIdle || c.mode != ModeIdle
	wasPrewarming := c.prewarming
	prevMode := c.mode
	var cancelProv string
	if len(c.rows) > 0 {
		cancelProv = c.rows[0].ProviderID
	} else {
		cancelProv = c.settings.ActiveProviderID
	}
	cancelDurMS := c.sessionDurationMSLocked()
	cancelApp := frontAppLabel(c.frontApp)
	cancelText := c.liveText
	if strings.TrimSpace(cancelText) == "" && strings.TrimSpace(c.pendingText) != "" {
		cancelText = c.pendingText
	}
	c.gen++
	c.segGen++
	postGen := c.gen
	c.jevToken++
	c.chimeGen.Add(1)
	c.recording = false
	c.stopPending = true
	c.choosePending = false
	c.pickRestoring = false
	c.committing = false
	c.phase = phaseIdle
	c.mode = ModeIdle
	c.lastLevel = 0
	if !c.pendingConfirming {
		c.clearPendingLocked()
	}
	c.focusDiscarded = false
	c.liveText = ""
	if !keepPreroll || !wasPrewarming {
		c.prewarming = false
		c.preroll.Drain()
	}
	c.cancelTimersLocked()
	capture := c.capture
	ducked := c.ducked
	ducker := c.ducker
	c.ducked = false
	segCancel := c.segCn
	c.segCn = nil
	cancel := c.sessionCn
	c.sessionCn = nil
	streams := c.collectStreamsLocked()
	c.sessions = nil
	c.rows = nil
	typer := c.typer
	c.typer = nil
	if typer != nil {
		typer.Abort()
	}
	return cancelEffects{
		postGen:       postGen,
		stopCapture:   (wasActive || wasPrewarming) && !(keepPreroll && wasPrewarming),
		capture:       capture,
		ducked:        ducked,
		ducker:        ducker,
		segCancel:     segCancel,
		sessionCancel: cancel,
		streams:       streams,
		typer:         typer,
		emitCancel:    prevMode != ModeIdle,
		outcome: UtteranceOutcome{
			Mode:       prevMode,
			Status:     "cancelled",
			DurationMS: cancelDurMS,
			ProviderID: cancelProv,
			TargetApp:  cancelApp,
			Text:       cancelText,
		},
	}
}

func (c *Controller) runCancelEffects(eff cancelEffects) {
	if eff.noop {
		return
	}
	if eff.stopCapture {
		c.stopCaptureIfIdle(eff.capture)
	}
	if eff.ducked && eff.ducker != nil {
		eff.ducker.SetActive(false)
	}
	if eff.segCancel != nil {
		eff.segCancel()
	}
	if eff.sessionCancel != nil {
		eff.sessionCancel()
	}
	if eff.typer != nil {
		eff.typer.Finish()
	}
	if len(eff.streams) > 0 {
		go c.cleanupStreams(eff.streams, true)
	}
	if eff.emitCancel {
		c.emitUtterance(eff.outcome)
	}
	c.emitHudIfGen(eff.postGen, 0, "", "", true)
	c.emitPickIfGen(eff.postGen)
}

// cancelSessionIfGen atomically validates expectedGen + stopping-single phase and
// transitions state to idle under a single lock acquisition, preventing TOCTOU races.
func (c *Controller) cancelSessionIfGen(expectedGen uint64, keepPreroll bool) bool {
	c.mu.Lock()
	if c.gen != expectedGen || c.recording || c.committing || c.phase != phaseStopping || c.mode != ModeSingle {
		c.mu.Unlock()
		return false
	}
	eff := c.cancelLocked(keepPreroll)
	c.mu.Unlock()
	c.runCancelEffects(eff)
	return !eff.noop
}

// CancelSession aborts capture (including prewarm capture), cancels provider sessions,
// restores volume, and returns to Idle.
func (c *Controller) CancelSession() {
	c.mu.Lock()
	eff := c.cancelLocked(false)
	c.mu.Unlock()
	c.runCancelEffects(eff)
}

// Shutdown cleans up the background volume ducker and any active session.
func (c *Controller) Shutdown() {
	c.CancelSession()
	if c.ducker != nil {
		c.ducker.Shutdown()
	}
}

type settleEffects struct {
	stopCapture   bool
	capture       audio.Capture
	ducked        bool
	ducker        *platform.OutputVolumeDucker
	segCancel     context.CancelFunc
	sessionCancel context.CancelFunc
	streams       []*slotStream
	typer         *platform.Typer
}

// beginCommitLocked claims exclusive commit ownership (c.committing = true) while keeping
// c.mode non-Idle so no new session can start and no CancelSession can conflict during write I/O.
func (c *Controller) beginCommitLocked(abortTyper bool) (*platform.Typer, settleEffects) {
	c.cancelTimersLocked()
	wasCap := c.recording || c.phase == phaseLive
	c.committing = true
	c.pickRestoring = false
	c.recording = false
	c.stopPending = false
	c.choosePending = false
	c.lastLevel = 0
	c.liveText = ""
	c.focusDiscarded = false
	if !c.pendingConfirming {
		c.clearPendingLocked()
	}
	typer := c.typer
	c.typer = nil
	if typer != nil && abortTyper {
		typer.Abort()
	}
	streams := c.collectStreamsLocked()
	c.sessions = nil
	c.rows = nil
	segCancel := c.segCn
	c.segCn = nil
	sessCancel := c.sessionCn
	c.sessionCn = nil
	ducked := c.ducked
	ducker := c.ducker
	c.ducked = false
	eff := settleEffects{
		stopCapture:   wasCap && !c.prewarming,
		capture:       c.capture,
		ducked:        ducked,
		ducker:        ducker,
		segCancel:     segCancel,
		sessionCancel: sessCancel,
		streams:       streams,
	}
	if abortTyper {
		eff.typer = typer
	}
	return typer, eff
}

// finishCommitLocked transitions an exclusively committing session to ModeIdle after its write
// (or pending handoff) completes, updating lastTranscript / pendingText atomically before Idle is published.
// When entering pending confirmation, any orphaned prewarm capture/preroll is reclaimed immediately.
func (c *Controller) finishCommitLocked(setLast bool, lastTxt string, holdPending bool, pendingTxt, prov, app string, durMS, latMS int64) (uint64, audio.Capture) {
	c.gen++
	c.segGen++
	settledGen := c.gen
	c.committing = false
	c.pickRestoring = false
	c.mode = ModeIdle
	c.phase = phaseIdle
	c.recording = false
	c.stopPending = false
	c.choosePending = false
	c.lastLevel = 0
	c.liveText = ""
	c.focusDiscarded = false
	if setLast && strings.TrimSpace(lastTxt) != "" && c.lastTranscriptGen < settledGen {
		c.lastTranscript = lastTxt
		c.lastTranscriptGen = settledGen
	}
	var stopPrewarmCap audio.Capture
	if holdPending && pendingTxt != "" {
		c.setPendingLocked(pendingTxt, prov, app, durMS, latMS)
		stopPrewarmCap = c.reclaimPrewarmLocked()
	}
	return settledGen, stopPrewarmCap
}

func (c *Controller) settleToIdleLocked(keepPrewarming, abortTyper bool) (uint64, settleEffects) {
	c.cancelTimersLocked()
	c.gen++
	c.segGen++
	settledGen := c.gen
	wasCap := c.recording || c.phase == phaseLive
	if !keepPrewarming {
		wasCap = wasCap || c.prewarming
		c.prewarming = false
		c.preroll.Drain()
	}
	c.mode = ModeIdle
	c.phase = phaseIdle
	c.recording = false
	c.stopPending = false
	c.choosePending = false
	c.pickRestoring = false
	c.committing = false
	c.lastLevel = 0
	c.liveText = ""
	if !c.pendingConfirming {
		c.clearPendingLocked()
	}
	c.focusDiscarded = false
	typer := c.typer
	c.typer = nil
	if typer != nil && abortTyper {
		typer.Abort()
	}
	streams := c.collectStreamsLocked()
	c.sessions = nil
	c.rows = nil
	segCancel := c.segCn
	c.segCn = nil
	sessCancel := c.sessionCn
	c.sessionCn = nil
	ducked := c.ducked
	ducker := c.ducker
	c.ducked = false
	eff := settleEffects{
		stopCapture:   wasCap && !(keepPrewarming && c.prewarming),
		capture:       c.capture,
		ducked:        ducked,
		ducker:        ducker,
		segCancel:     segCancel,
		sessionCancel: sessCancel,
		streams:       streams,
	}
	if abortTyper {
		eff.typer = typer
	}
	return settledGen, eff
}

func (c *Controller) runSettleEffects(eff settleEffects) {
	if eff.stopCapture {
		c.stopCaptureIfIdle(eff.capture)
	}
	if eff.ducked && eff.ducker != nil {
		eff.ducker.SetActive(false)
	}
	if eff.segCancel != nil {
		eff.segCancel()
	}
	if eff.sessionCancel != nil {
		eff.sessionCancel()
	}
	if eff.typer != nil {
		eff.typer.Finish()
	}
	if len(eff.streams) > 0 {
		go c.cleanupStreams(eff.streams, false)
	}
}

func (c *Controller) finishToIdleKeepHud(gen uint64) (uint64, bool) {
	c.mu.Lock()
	if c.gen != gen {
		c.mu.Unlock()
		return 0, false
	}
	settledGen, eff := c.settleToIdleLocked(true, true)
	c.mu.Unlock()
	c.runSettleEffects(eff)
	c.emitPickIfGen(settledGen)
	return settledGen, true
}

func (c *Controller) finishToIdle(gen uint64) {
	if settledGen, ok := c.finishToIdleKeepHud(gen); ok {
		c.emitHudIfGen(settledGen, 0, "", "", true)
	}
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
	c.emitHudIfGen(0, level, text, errMsg, true)
}

func (c *Controller) emitHudExplicit(level float32, text, errMsg string, allowToast bool) {
	c.emitHudIfGen(0, level, text, errMsg, allowToast)
}

func (c *Controller) emitHudIfGen(expectedGen uint64, level float32, text, errMsg string, allowToast bool) {
	c.mu.Lock()
	if expectedGen != 0 && c.gen != expectedGen {
		c.mu.Unlock()
		return
	}
	cb := c.callbacks.OnHud
	if cb == nil {
		c.mu.Unlock()
		return
	}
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
		mode = ModeIdle
	}
	c.hudSeq++
	snap := HudSnapshot{
		Seq:            c.hudSeq,
		Mode:           mode,
		Recording:      c.recording && mode == ModeSingle,
		Processing:     !c.recording && c.phase == phaseStopping && mode == ModeSingle,
		StreamTyping:   c.settings.StreamTyping && mode == ModeSingle,
		ProviderLabel:  provLabel,
		PendingConfirm: pending,
		Level:          level,
		Text:           text,
		Err:            errMsg,
	}
	c.mu.Unlock()
	cb(snap)
}

func (c *Controller) emitPick() {
	c.emitPickIfGen(0)
}

func (c *Controller) emitPickIfGen(expectedGen uint64) {
	c.mu.Lock()
	if expectedGen != 0 && c.gen != expectedGen {
		c.mu.Unlock()
		return
	}
	cb := c.callbacks.OnPick
	if cb == nil {
		c.mu.Unlock()
		return
	}
	var rows []CandidateRow
	if c.mode == ModePick {
		rows = make([]CandidateRow, len(c.rows))
		copy(rows, c.rows)
	}
	lvl := float32(0)
	if c.recording && c.mode == ModePick {
		lvl = c.lastLevel
	}
	c.pickSeq++
	snap := PickSnapshot{
		Seq:          c.pickSeq,
		Mode:         c.mode,
		Recording:    c.recording && c.mode == ModePick,
		AutoStop:     c.autoStop,
		Level:        lvl,
		HoldKeyLabel: c.settings.HoldKeyLabel,
		TapKeyLabel:  c.settings.TapKeyLabel,
		Rows:         rows,
		Selected:     c.selected,
		Jev:          c.jevState,
	}
	c.mu.Unlock()
	cb(snap)
}

func (c *Controller) emitCompare() {
	c.emitCompareIfGen(0)
}

func (c *Controller) emitCompareIfGen(expectedGen uint64) {
	c.mu.Lock()
	if expectedGen != 0 && c.gen != expectedGen {
		c.mu.Unlock()
		return
	}
	cb := c.callbacks.OnCompare
	if cb == nil || c.mode != ModeCompare {
		c.mu.Unlock()
		return
	}
	rows := make([]CandidateRow, len(c.rows))
	copy(rows, c.rows)
	c.mu.Unlock()
	cb(rows)
}
