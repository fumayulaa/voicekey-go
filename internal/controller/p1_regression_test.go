package controller

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type inspectableBackend struct {
	stubBackend
	frontApp platform.FrontApp
	pasteErr error
	typeErr  error
}

func (b *inspectableBackend) FrontApplication() platform.FrontApp {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.frontApp.Valid() {
		return b.frontApp
	}
	return platform.FrontApp{Name: "Editor", PID: 1001, Handle: 0xAA01, FocusHandle: 0xF1, HasCaret: true}
}

func (b *inspectableBackend) Backspace(n int) error {
	b.mu.Lock()
	b.backsp += n
	if b.frontApp.HasCaret {
		b.frontApp.CaretStart -= n
		b.frontApp.CaretEnd = b.frontApp.CaretStart
	}
	b.mu.Unlock()
	return nil
}

func (b *inspectableBackend) TypeText(s string) error {
	b.mu.Lock()
	terr := b.typeErr
	if terr == nil {
		b.typed += s
		if b.frontApp.HasCaret {
			cnt := utf8.RuneCountInString(s)
			b.frontApp.CaretStart += cnt
			b.frontApp.CaretEnd = b.frontApp.CaretStart
		}
	}
	b.mu.Unlock()
	return terr
}

func (b *inspectableBackend) PasteText(ctx context.Context, s string) error {
	b.mu.Lock()
	err := b.pasteErr
	b.mu.Unlock()
	if err != nil {
		return err
	}
	return b.stubBackend.PasteText(ctx, s)
}

type recordingSession struct {
	mu       sync.Mutex
	frames   []vktypes.EncodedFrame
	finished bool
	canceled bool
	onEvent  func(vktypes.TranscriptEvent)
	onPush   func(vktypes.EncodedFrame)
	id       string
	text     string
}

func (s *recordingSession) PushFrame(_ context.Context, f vktypes.EncodedFrame) error {
	if s.onPush != nil {
		s.onPush(f)
	}
	s.mu.Lock()
	s.frames = append(s.frames, f)
	s.mu.Unlock()
	return nil
}

func (s *recordingSession) Finish(context.Context) error {
	s.mu.Lock()
	s.finished = true
	s.mu.Unlock()
	if s.onEvent != nil && s.text != "" {
		s.onEvent(vktypes.TranscriptEvent{
			ProviderID: s.id,
			Type:       vktypes.EventFinal,
			Text:       s.text,
		})
	}
	return nil
}

func (s *recordingSession) Cancel() error {
	s.mu.Lock()
	s.canceled = true
	s.mu.Unlock()
	return nil
}

type recordingProvider struct {
	id         string
	spec       vktypes.AudioSpec
	text       string
	mu         sync.Mutex
	sessions   []*recordingSession
	lastSess   *recordingSession
	onStart    func(sessIdx int, sess *recordingSession, onEvent func(vktypes.TranscriptEvent))
	startBlock func(sessIdx int)
}

func (p *recordingProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.id,
		Name:    p.id,
		Version: "1.0.3",
		API:     "v1",
		Kind:    "asr",
		Audio:   p.spec,
	}
}
func (p *recordingProvider) Init(map[string]any, string) error        { return nil }
func (p *recordingProvider) Prewarm(context.Context) error            { return nil }
func (p *recordingProvider) VerifyAuth(context.Context, string) error { return nil }
func (p *recordingProvider) Close() error                             { return nil }
func (p *recordingProvider) StartSession(_ context.Context, _ string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	p.mu.Lock()
	idx := len(p.sessions)
	sess := &recordingSession{id: p.id, text: p.text, onEvent: onEvent}
	p.sessions = append(p.sessions, sess)
	p.lastSess = sess
	p.mu.Unlock()

	if p.startBlock != nil {
		p.startBlock(idx)
	}
	if p.onStart != nil {
		p.onStart(idx, sess, onEvent)
	}
	return sess, nil
}

func taggedFrame(tag int16) []int16 {
	f := make([]int16, 320)
	f[0] = tag
	return f
}

func TestP1OpusEncodeFailureFailsOnlyOpusProviderWithoutRawPCMFallback(t *testing.T) {
	bk := &inspectableBackend{}
	cap := audio.NewFakeCapture()

	opusProv := &recordingProvider{
		id:   "baidu",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecOpus, SampleRate: 16000, FrameMS: 20},
	}
	pcmProv := &recordingProvider{
		id:   "iflytek",
		text: "讯飞正常输出",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
	}

	ctl := NewController(Config{
		Backend: bk,
		Capture: cap,
		OpusEncode: func(context.Context, vktypes.AudioSpec, []int16) ([]byte, uint32, error) {
			return nil, 0, errors.New("simulated opus failure")
		},
		Providers: []vktypes.Provider{opusProv, pcmProv},
		Settings: Settings{
			PickMode:         true,
			MultiProviderIDs: []string{"baidu", "iflytek"},
		},
	})
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	cap.PushFrame(make([]int16, 320))
	if err := ctl.StopRecording(context.Background()); err != nil {
		t.Fatal(err)
	}

	opusProv.mu.Lock()
	opSess := opusProv.lastSess
	opusProv.mu.Unlock()
	opSess.mu.Lock()
	gotOpusFrames := len(opSess.frames)
	opSess.mu.Unlock()
	if gotOpusFrames != 0 {
		t.Fatalf("expected 0 fabricated raw PCM frames sent to Opus provider on encode error, got %d", gotOpusFrames)
	}

	rows := ctl.Rows()
	if len(rows) != 2 || rows[0].State != RowError || rows[1].State != RowFinal {
		t.Fatalf("expected [RowError, RowFinal], got %+v", rows)
	}
}

func TestP1PrewarmHandshakeLiveExactOrderAndCancelledGen1NeverZeroesGen2Queue(t *testing.T) {
	bk := &inspectableBackend{}
	cap := audio.NewFakeCapture()

	handshakeEntered := make(chan struct{})
	handshakeRelease := make(chan struct{})

	prov := &recordingProvider{
		id:   "qwen",
		text: "ok",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
		startBlock: func(idx int) {
			if idx == 0 {
				close(handshakeEntered)
				<-handshakeRelease
			}
		},
	}
	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{prov},
		Settings:  Settings{ActiveProviderID: "qwen"},
	})
	defer ctl.Shutdown()

	// 1. Push 2 preroll frames tagged 101, 102.
	ctl.Prewarm(context.Background())
	cap.PushFrame(taggedFrame(101))
	cap.PushFrame(taggedFrame(102))

	// 2. StartSession blocks in provider handshake; push frame 103 mid-handshake!
	startDone := make(chan error, 1)
	go func() {
		startDone <- ctl.StartSession(context.Background(), false)
	}()
	<-handshakeEntered
	cap.PushFrame(taggedFrame(103))

	if err := ctl.StartSession(context.Background(), true); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy during handshake, got %v", err)
	}

	close(handshakeRelease)
	if err := <-startDone; err != nil {
		t.Fatal(err)
	}

	// 3. Push 2 post-handshake live frames tagged 104, 105.
	cap.PushFrame(taggedFrame(104))
	cap.PushFrame(taggedFrame(105))

	prov.mu.Lock()
	sess := prov.lastSess
	prov.mu.Unlock()
	sess.mu.Lock()
	frames := append([]vktypes.EncodedFrame(nil), sess.frames...)
	sess.mu.Unlock()

	if len(frames) != 5 {
		t.Fatalf("expected 5 ordered frames, got %d", len(frames))
	}
	wantTags := []int16{101, 102, 103, 104, 105}
	for i, f := range frames {
		wantSeq := uint32(i + 1)
		if f.Seq != wantSeq || f.PCM16[0] != wantTags[i] {
			t.Fatalf("frame[%d]: got seq=%d tag=%d, want seq=%d tag=%d",
				i, f.Seq, f.PCM16[0], wantSeq, wantTags[i])
		}
	}
	_ = ctl.StopRecording(context.Background())

	// 4. DETERMINISTIC CROSS-GENERATION INTERLEAVING TEST:
	// Gen 1 flushes preroll frame 200 and blocks inside PushFrame (outside c.mu).
	// User calls CancelSession(), then immediately Prewarm() (frame 201) + StartSession() (Gen 2).
	// Gen 2 blocks in StartSession handshake while frame 202 arrives into Gen 2's handshakeBuf.
	// THEN Gen 1's blocked PushFrame returns and hits the `c.gen != gen` flush-loop exit!
	// Gen 1 MUST NOT zero Gen 2's handshakeBuf — Gen 2 must receive [201, 202, 203] with seq [1, 2, 3]!
	gen1PushEntered := make(chan struct{})
	gen1PushRelease := make(chan struct{})
	gen2HsEntered := make(chan struct{})
	gen2HsRelease := make(chan struct{})

	interleaveCap := audio.NewFakeCapture()
	interleaveProv := &recordingProvider{
		id:   "doubao",
		text: "gen2-ok",
		spec: vktypes.DefaultSpeechSpec(),
		startBlock: func(idx int) {
			if idx == 1 {
				close(gen2HsEntered)
				<-gen2HsRelease
			}
		},
		onStart: func(idx int, s *recordingSession, _ func(vktypes.TranscriptEvent)) {
			if idx == 0 {
				var pushOnce sync.Once
				s.onPush = func(vktypes.EncodedFrame) {
					pushOnce.Do(func() {
						close(gen1PushEntered)
						<-gen1PushRelease
					})
				}
			}
		},
	}
	ctlInterleave := NewController(Config{
		Backend:   bk,
		Capture:   interleaveCap,
		Providers: []vktypes.Provider{interleaveProv},
		Settings:  Settings{ActiveProviderID: "doubao"},
	})
	defer ctlInterleave.Shutdown()

	ctlInterleave.Prewarm(context.Background())
	interleaveCap.PushFrame(taggedFrame(200))

	gen1Done := make(chan error, 1)
	go func() {
		gen1Done <- ctlInterleave.StartSession(context.Background(), false)
	}()
	<-gen1PushEntered // Gen 1 is now paused mid-flush outside c.mu!

	// Cancel Gen 1, prewarm Gen 2 with frame 201, and start Gen 2 (blocked in handshake):
	ctlInterleave.CancelSession()
	ctlInterleave.Prewarm(context.Background())
	interleaveCap.PushFrame(taggedFrame(201))

	gen2Done := make(chan error, 1)
	go func() {
		gen2Done <- ctlInterleave.StartSession(context.Background(), false)
	}()
	<-gen2HsEntered
	// Buffer frame 202 into Gen 2's handshakeBuf while Gen 2 is handshaking:
	interleaveCap.PushFrame(taggedFrame(202))

	// Now wake up Gen 1 so its flush loop executes the `c.gen != gen` exit while Gen 2 has frame 202 queued!
	close(gen1PushRelease)
	if err := <-gen1Done; err != nil {
		t.Fatal(err)
	}

	// Release Gen 2 handshake and push live frame 203:
	close(gen2HsRelease)
	if err := <-gen2Done; err != nil {
		t.Fatal(err)
	}
	interleaveCap.PushFrame(taggedFrame(203))

	interleaveProv.mu.Lock()
	gen2Sess := interleaveProv.sessions[1]
	interleaveProv.mu.Unlock()

	gen2Sess.mu.Lock()
	g2Frames := append([]vktypes.EncodedFrame(nil), gen2Sess.frames...)
	gen2Sess.mu.Unlock()

	if len(g2Frames) != 3 {
		t.Fatalf("expected Gen 2 to receive all 3 frames [201, 202, 203] without Gen 1 clobbering handshakeBuf, got %d frames: %+v", len(g2Frames), g2Frames)
	}
	wantG2 := []int16{201, 202, 203}
	for i, f := range g2Frames {
		if f.Seq != uint32(i+1) || f.PCM16[0] != wantG2[i] {
			t.Fatalf("Gen 2 frame[%d]: got seq=%d tag=%d, want seq=%d tag=%d", i, f.Seq, f.PCM16[0], i+1, wantG2[i])
		}
	}
}

func TestP1PartialThenErrorNeverAutoPastesAndPendingUserEntrypoints(t *testing.T) {
	// Part A: Partial -> Error in non-streaming mode must NEVER auto-paste partial text!
	bkErr := &inspectableBackend{}
	cap := audio.NewFakeCapture()
	var emitErrFn func(vktypes.TranscriptEvent)
	errProv := &recordingProvider{
		id:   "baidu",
		spec: vktypes.DefaultSpeechSpec(),
		onStart: func(_ int, _ *recordingSession, onEvent func(vktypes.TranscriptEvent)) {
			emitErrFn = onEvent
		},
	}
	ctlErr := NewController(Config{
		Backend:   bkErr,
		Capture:   cap,
		Providers: []vktypes.Provider{errProv},
		Settings: Settings{
			ActiveProviderID: "baidu",
			StreamTyping:     false,
		},
	})
	defer ctlErr.Shutdown()

	if err := ctlErr.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	emitErrFn(vktypes.TranscriptEvent{ProviderID: "baidu", Type: vktypes.EventPartial, Text: "残缺识别结果"})
	emitErrFn(vktypes.TranscriptEvent{ProviderID: "baidu", Type: vktypes.EventError, Message: "HTTP 502"})
	bkErr.mu.Lock()
	pastedCount := len(bkErr.pasted)
	typedErr := bkErr.typed
	bkErr.mu.Unlock()
	if pastedCount != 0 || typedErr != "" {
		t.Fatalf("expected ZERO auto-paste/type on Partial->Error, got pasted=%d typed=%q", pastedCount, typedErr)
	}

	// Part B: Intra-window control switch surfaces PendingConfirm=true on HudSnapshot,
	// blocks new StartSession with ErrPendingConfirmation, retains pendingText if paste/type fails,
	// commits via Enter hotkey (HotPick SpecialEnter), and supports Esc dismissal!
	var lastHud HudSnapshot
	var hudMu sync.Mutex
	bk := &inspectableBackend{
		frontApp: platform.FrontApp{
			Name:        "AppA",
			PID:         1001,
			Handle:      0x1111,
			FocusHandle: 0xA1,
			CaretStart:  0,
			CaretEnd:    0,
			HasCaret:    true,
		},
	}
	var emitFn func(vktypes.TranscriptEvent)
	prov := &recordingProvider{
		id:   "iflytek",
		spec: vktypes.DefaultSpeechSpec(),
		onStart: func(_ int, _ *recordingSession, onEvent func(vktypes.TranscriptEvent)) {
			emitFn = onEvent
		},
	}
	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{prov},
		Settings: Settings{
			ActiveProviderID: "iflytek",
			StreamTyping:     true,
		},
		Callbacks: Callbacks{
			OnHud: func(s HudSnapshot) {
				hudMu.Lock()
				lastHud = s
				hudMu.Unlock()
			},
		},
	})
	defer ctl.Shutdown()

	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	emitFn(vktypes.TranscriptEvent{ProviderID: "iflytek", Type: vktypes.EventPartial, Text: "你好世界"})
	bk.mu.Lock()
	bk.frontApp.FocusHandle = 0xA2
	bk.mu.Unlock()
	emitFn(vktypes.TranscriptEvent{ProviderID: "iflytek", Type: vktypes.EventFinal, Text: "你好Go语言"})

	hudMu.Lock()
	hs := lastHud
	hudMu.Unlock()
	if !hs.PendingConfirm || hs.Mode != ModeIdle || hs.Text != "你好Go语言" || hs.Err != FocusChangedWarning {
		t.Fatalf("expected HudSnapshot{Mode:Idle, PendingConfirm:true, Text:'你好Go语言', Err:FocusChangedWarning}, got %+v", hs)
	}

	// New StartSession while pending must be blocked with ErrPendingConfirmation (never silently lost!).
	if err := ctl.StartSession(context.Background(), true); !errors.Is(err, ErrPendingConfirmation) {
		t.Fatalf("expected ErrPendingConfirmation while pending text awaits confirmation, got %v", err)
	}

	// Simulate transient PasteText + TypeText failure -> pendingText MUST be retained!
	bk.mu.Lock()
	bk.pasteErr = errors.New("clipboard busy")
	bk.typeErr = errors.New("uipi blocked")
	bk.mu.Unlock()
	if err := ctl.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotPick, Pick: platform.SpecialEnter}); err == nil {
		t.Fatal("expected error when both PasteText and TypeText fail")
	}
	if ctl.PendingTranscript() != "你好Go语言" {
		t.Fatalf("expected PendingTranscript retained after failed commit, got %q", ctl.PendingTranscript())
	}

	// Restore PasteText and confirm via user Enter hotkey (HotPick SpecialEnter) -> pasted & cleared!
	bk.mu.Lock()
	bk.pasteErr = nil
	bk.typeErr = nil
	bk.mu.Unlock()
	if err := ctl.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotPick, Pick: platform.SpecialEnter}); err != nil {
		t.Fatalf("Enter hotkey confirmation failed: %v", err)
	}
	if ctl.PendingTranscript() != "" {
		t.Fatalf("expected PendingTranscript cleared after successful Enter commit, got %q", ctl.PendingTranscript())
	}
	bk.mu.Lock()
	pastedOK := len(bk.pasted) == 1 && bk.pasted[0] == "你好Go语言"
	bk.mu.Unlock()
	if !pastedOK {
		t.Fatalf("expected '你好Go语言' pasted into new focus, got %+v", bk.pasted)
	}

	// Also test user Escape dismissal path:
	bk.mu.Lock()
	bk.frontApp.FocusHandle = 0xA1
	bk.frontApp.CaretStart = 0
	bk.frontApp.CaretEnd = 0
	bk.mu.Unlock()
	if err := ctl.StartSession(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	emitFn(vktypes.TranscriptEvent{ProviderID: "iflytek", Type: vktypes.EventPartial, Text: "草稿一"})
	bk.mu.Lock()
	bk.frontApp.FocusHandle = 0xA3
	bk.mu.Unlock()
	emitFn(vktypes.TranscriptEvent{ProviderID: "iflytek", Type: vktypes.EventFinal, Text: "草稿二"})
	if ctl.PendingTranscript() != "草稿二" {
		t.Fatalf("expected pending '草稿二', got %q", ctl.PendingTranscript())
	}
	if err := ctl.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotEscape}); err != nil {
		t.Fatal(err)
	}
	if ctl.PendingTranscript() != "" {
		t.Fatalf("expected PendingTranscript dismissed by Escape, got %q", ctl.PendingTranscript())
	}
}

func TestP1RealPlatformBackendMissingHelpersRetainsPendingTranscript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("headless empty-PATH real backend test runs on Linux CI")
	}
	// Use a REAL platform.DefaultBackend() with an empty PATH and unset DISPLAY/WAYLAND_DISPLAY so both
	// real PasteText and real TypeText fail closed (verifying zero false-success nil returns!).
	t.Setenv("PATH", t.TempDir())
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")

	realBk := platform.DefaultBackend()
	cap := audio.NewFakeCapture()
	prov := &recordingProvider{
		id:   "doubao",
		spec: vktypes.DefaultSpeechSpec(),
	}
	ctl := NewController(Config{
		Backend:   realBk,
		Capture:   cap,
		Providers: []vktypes.Provider{prov},
		Settings:  Settings{ActiveProviderID: "doubao", StreamTyping: true},
	})
	defer ctl.Shutdown()

	ctl.mu.Lock()
	ctl.pendingText = "真实后端注入失败不丢稿"
	ctl.mu.Unlock()

	err := ctl.ConfirmPendingCommit(context.Background())
	if err == nil {
		t.Fatal("expected real Linux backend with missing helpers to return error on ConfirmPendingCommit")
	}
	if got := ctl.PendingTranscript(); got != "真实后端注入失败不丢稿" {
		t.Fatalf("expected PendingTranscript retained when real backend injection fails, got %q", got)
	}
}
