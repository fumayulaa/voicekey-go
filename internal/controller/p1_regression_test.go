package controller

import (
	"context"
	"errors"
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
	b.typed += s
	if b.frontApp.HasCaret {
		cnt := utf8.RuneCountInString(s)
		b.frontApp.CaretStart += cnt
		b.frontApp.CaretEnd = b.frontApp.CaretStart
	}
	b.mu.Unlock()
	return nil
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
	id       string
	text     string
}

func (s *recordingSession) PushFrame(_ context.Context, f vktypes.EncodedFrame) error {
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
	lastSess   *recordingSession
	onStart    func(onEvent func(vktypes.TranscriptEvent))
	startBlock func()
}

func (p *recordingProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.id,
		Name:    p.id,
		Version: "1.0.2",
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
	if p.startBlock != nil {
		p.startBlock()
	}
	sess := &recordingSession{id: p.id, text: p.text, onEvent: onEvent}
	p.mu.Lock()
	p.lastSess = sess
	p.mu.Unlock()
	if p.onStart != nil {
		p.onStart(onEvent)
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

func TestP1PrewarmHandshakeLiveExactOrderMonotonicSeqAndStopDuringHandshake(t *testing.T) {
	bk := &inspectableBackend{}
	cap := audio.NewFakeCapture()

	handshakeEntered := make(chan struct{})
	handshakeRelease := make(chan struct{})
	var once sync.Once

	prov := &recordingProvider{
		id:   "qwen",
		text: "ok",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
		startBlock: func() {
			once.Do(func() {
				close(handshakeEntered)
				<-handshakeRelease
			})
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

	// Duplicate StartSession while handshaking must return ErrSessionBusy.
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

	// 4. Test StopRecording called WHILE slow provider handshake is still blocked:
	// late StartSession return must NOT leave microphone running!
	hs2Enter := make(chan struct{})
	hs2Rel := make(chan struct{})
	slowProv := &recordingProvider{
		id:   "slow",
		text: "done",
		spec: vktypes.DefaultSpeechSpec(),
		startBlock: func() {
			close(hs2Enter)
			<-hs2Rel
		},
	}
	cap2 := audio.NewFakeCapture()
	ctl2 := NewController(Config{
		Backend:   bk,
		Capture:   cap2,
		Providers: []vktypes.Provider{slowProv},
		Settings:  Settings{ActiveProviderID: "slow"},
	})
	defer ctl2.Shutdown()

	done2 := make(chan error, 1)
	go func() {
		done2 <- ctl2.StartSession(context.Background(), false)
	}()
	<-hs2Enter
	if err := ctl2.StopRecording(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(hs2Rel)
	if err := <-done2; err != nil {
		t.Fatal(err)
	}
	if cap2.IsRunning() {
		t.Fatal("expected microphone capture to stay stopped when StopRecording preceded late handshake completion")
	}
}

func TestP1PartialThenErrorNeverAutoPastesAndSameWindowFocusExposesPending(t *testing.T) {
	// Part A: Partial -> Error in non-streaming mode must NEVER auto-paste partial text!
	bkErr := &inspectableBackend{}
	cap := audio.NewFakeCapture()
	var emitErrFn func(vktypes.TranscriptEvent)
	errProv := &recordingProvider{
		id:   "baidu",
		spec: vktypes.DefaultSpeechSpec(),
		onStart: func(onEvent func(vktypes.TranscriptEvent)) {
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

	// Part B: Same window (HWND 0x1111), user switches input box (FocusHandle 0xA1 -> 0xA2):
	// destructive backspace halts, HUD surfaces FocusChangedWarning + pending text, and
	// ConfirmPendingCommit commits on explicit user confirmation!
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
		onStart: func(onEvent func(vktypes.TranscriptEvent)) {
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
	// Intra-window focus switch to a second input field (same HWND 0x1111, FocusHandle 0xA2):
	bk.mu.Lock()
	bk.frontApp.FocusHandle = 0xA2
	bk.mu.Unlock()

	emitFn(vktypes.TranscriptEvent{ProviderID: "iflytek", Type: vktypes.EventFinal, Text: "你好Go语言"})

	bk.mu.Lock()
	gotBacksp := bk.backsp
	bk.mu.Unlock()
	if gotBacksp != 0 {
		t.Fatalf("expected 0 destructive backspaces after intra-window control switch, got %d", gotBacksp)
	}
	if ctl.PendingTranscript() != "你好Go语言" {
		t.Fatalf("expected PendingTranscript '你好Go语言', got %q", ctl.PendingTranscript())
	}
	hudMu.Lock()
	hs := lastHud
	hudMu.Unlock()
	if hs.Err != FocusChangedWarning || hs.Text != "你好Go语言" {
		t.Fatalf("expected HUD to surface pending text & FocusChangedWarning, got %+v", hs)
	}
	if err := ctl.ConfirmPendingCommit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ctl.PendingTranscript() != "" {
		t.Fatal("expected PendingTranscript cleared after ConfirmPendingCommit")
	}
}
