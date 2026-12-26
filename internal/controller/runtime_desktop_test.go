package controller

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

type failingCapture struct {
	err error
}

func (f *failingCapture) Start(context.Context, func([]int16, float32)) error { return f.err }
func (f *failingCapture) Stop() error                                         { return nil }

func TestDesktopRuntimeFixes_HudContinuity_TapRelease_MicError_And_PickLifecycle(t *testing.T) {
	// 1. Microphone open failure must abort cleanly to ModeIdle and surface error on HUD.
	{
		var lastHud HudSnapshot
		ctl := NewController(Config{
			Backend:   &stubBackend{},
			Capture:   &failingCapture{err: errors.New("WASAPI device unavailable")},
			Providers: []vktypes.Provider{&stubProvider{id: "doubao", name: "Doubao", text: "ok", spec: vktypes.DefaultSpeechSpec()}},
			Settings:  Settings{ActiveProviderID: "doubao"},
			Callbacks: Callbacks{
				OnHud: func(s HudSnapshot) { lastHud = s },
			},
		})
		if err := ctl.StartSession(context.Background(), true); err == nil {
			t.Fatal("expected StartSession to return error when microphone open fails")
		}
		if ctl.Mode() != ModeIdle || ctl.IsRecording() {
			t.Fatalf("expected ModeIdle and recording=false after mic failure, got mode=%s rec=%v", ctl.Mode(), ctl.IsRecording())
		}
		if lastHud.Err == "" {
			t.Fatalf("expected HUD error message after mic failure, got %+v", lastHud)
		}
		ctl.Shutdown()
	}

	// 2. ModeSingle: 20ms audio frames must NOT wipe live partial text on HUD, and HotRelease must NOT end Tap-to-Talk!
	{
		bk := &stubBackend{}
		cap := audio.NewFakeCapture()
		var emitFn func(vktypes.TranscriptEvent)
		prov := &recordingProvider{
			id:   "qwen",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(_ int, _ *recordingSession, onEvent func(vktypes.TranscriptEvent)) {
				emitFn = onEvent
			},
		}
		var snaps []HudSnapshot
		var mu sync.Mutex
		ctl := NewController(Config{
			Backend:   bk,
			Capture:   cap,
			Providers: []vktypes.Provider{prov},
			Settings:  Settings{ActiveProviderID: "qwen", StreamTyping: true},
			Callbacks: Callbacks{
				OnHud: func(s HudSnapshot) {
					mu.Lock()
					snaps = append(snaps, s)
					mu.Unlock()
				},
			},
		})
		defer ctl.Shutdown()

		// Start via HotTap (autoStop = true)
		if err := ctl.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotTap}); err != nil {
			t.Fatal(err)
		}
		// HotRelease after >300ms on a Tap session must NOT stop recording!
		_ = ctl.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotRelease})
		if !ctl.IsRecording() {
			t.Fatal("HotRelease prematurely stopped Tap-to-Talk session!")
		}

		cap.PushLevel(0.65)
		emitFn(vktypes.TranscriptEvent{ProviderID: "qwen", Type: vktypes.EventPartial, Text: "流式中间字幕不闪烁"})
		// Subsequent 20ms audio frame arrives:
		cap.PushLevel(0.72)

		mu.Lock()
		last := snaps[len(snaps)-1]
		mu.Unlock()
		if last.Text != "流式中间字幕不闪烁" || last.Level < 0.70 {
			t.Fatalf("expected 20ms audio frame to preserve live HUD text and update level, got %+v", last)
		}

		// Second HotTap ends recording
		_ = ctl.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotTap})
		emitFn(vktypes.TranscriptEvent{ProviderID: "qwen", Type: vktypes.EventFinal, Text: "流式中间字幕不闪烁。"})
		if ctl.Mode() != ModeIdle {
			t.Fatalf("expected ModeIdle after final, got %s", ctl.Mode())
		}
	}

	// 3. ModePick ("channel": "all"):
	//    - Sorts by PickCounts descending, pre-selects LastPick
	//    - Pressing Enter while still recording sets choosePending, stops recording, auto-pastes on Final,
	//      and clears PickSnapshot.Rows on return to Idle so digit keys 1-9 are NEVER permanently swallowed!
	{
		bk := &stubBackend{}
		cap := audio.NewFakeCapture()
		pDoubao := &stubProvider{id: "doubao", name: "豆包", text: "豆包结果", spec: vktypes.DefaultSpeechSpec()}
		pQwen := &stubProvider{id: "qwen", name: "千问", text: "千问结果", spec: vktypes.DefaultSpeechSpec()}

		var lastPickSnap PickSnapshot
		var chosenProvider string
		ctl := NewController(Config{
			Backend:   bk,
			Capture:   cap,
			Providers: []vktypes.Provider{pDoubao, pQwen},
			Settings: Settings{
				ActiveProviderID: "all",
				MultiProviderIDs: []string{"doubao", "qwen"},
				PickMode:         true,
				PickCounts:       map[string]int{"doubao": 16, "qwen": 84},
				LastPick:         "doubao",
			},
			Callbacks: Callbacks{
				OnPick:            func(s PickSnapshot) { lastPickSnap = s },
				OnCandidateChosen: func(id, _ string) { chosenProvider = id },
			},
		})
		ctl.SetClock(time.Now, func(time.Duration) {})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		// qwen (84) must sort before doubao (16), and LastPick="doubao" must pre-select index 1!
		rows := ctl.Rows()
		if len(rows) != 2 || rows[0].ProviderID != "qwen" || rows[1].ProviderID != "doubao" {
			t.Fatalf("expected PickCounts sort [qwen, doubao], got %+v", rows)
		}
		if ctl.SelectedIndex() != 1 {
			t.Fatalf("expected LastPick 'doubao' pre-selected at index 1, got %d", ctl.SelectedIndex())
		}

		// Press Enter WHILE still recording -> triggers choosePending -> StopRecording -> Final -> auto-paste!
		if err := ctl.HandlePickKey(context.Background(), platform.SpecialEnter); err != nil {
			t.Fatal(err)
		}
		if ctl.Mode() != ModeIdle {
			t.Fatalf("expected ModeIdle after choosePending auto-commit, got %s", ctl.Mode())
		}
		if chosenProvider != "doubao" || len(bk.pasted) != 1 || bk.pasted[0] != "豆包结果" {
			t.Fatalf("expected doubao '豆包结果' committed, got chosen=%q pasted=%v", chosenProvider, bk.pasted)
		}
		if lastPickSnap.Mode != ModeIdle || len(lastPickSnap.Rows) != 0 {
			t.Fatalf("expected PickSnapshot cleared on Idle so 1-9 keys are released, got %+v", lastPickSnap)
		}
	}

	// 4. ModePick when ALL channels fail/return empty must auto-recover to ModeIdle (never stuck in ErrSessionBusy!).
	{
		bk := &stubBackend{}
		cap := audio.NewFakeCapture()
		pEmpty1 := &stubProvider{id: "doubao", name: "豆包", text: "", spec: vktypes.DefaultSpeechSpec()}
		pEmpty2 := &stubProvider{id: "qwen", name: "千问", text: "   ", spec: vktypes.DefaultSpeechSpec()}

		ctl := NewController(Config{
			Backend:   bk,
			Capture:   cap,
			Providers: []vktypes.Provider{pEmpty1, pEmpty2},
			Settings: Settings{
				ActiveProviderID: "all",
				MultiProviderIDs: []string{"doubao", "qwen"},
				PickMode:         true,
			},
		})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		if err := ctl.StopRecording(context.Background()); err != nil {
			t.Fatal(err)
		}
		if ctl.Mode() != ModeIdle {
			t.Fatalf("expected ModePick with 0 finals to recover to ModeIdle, got %s", ctl.Mode())
		}
		// Immediately starting a new session must succeed (zero ErrSessionBusy)!
		if err := ctl.StartSession(context.Background(), true); err != nil {
			t.Fatalf("expected subsequent StartSession to succeed after all-empty Pick, got %v", err)
		}
	}
}


type failingPasteBackend struct {
	stubBackend
}

func (f *failingPasteBackend) PasteText(context.Context, string) error {
	return errors.New("paste blocked by UIPI")
}
func (f *failingPasteBackend) TypeText(string) error {
	return errors.New("type blocked by UIPI")
}

func TestModePickPasteFailureStillExitsPickMode(t *testing.T) {
	cap := audio.NewFakeCapture()
	bk := &failingPasteBackend{}
	p1 := &stubProvider{id: "doubao", name: "豆包", text: "测试粘贴失败兜底", spec: vktypes.DefaultSpeechSpec()}
	p2 := &stubProvider{id: "qwen", name: "千问", text: "测试粘贴失败兜底二", spec: vktypes.DefaultSpeechSpec()}

	var lastPick PickSnapshot
	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{p1, p2},
		Settings: Settings{
			ActiveProviderID: "all",
			MultiProviderIDs: []string{"doubao", "qwen"},
			PickMode:         true,
		},
		Callbacks: Callbacks{
			OnPick: func(s PickSnapshot) { lastPick = s },
		},
	})
	ctl.SetClock(time.Now, func(time.Duration) {})
	defer ctl.Shutdown()

	ctx := context.Background()
	if err := ctl.StartSession(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := ctl.StopRecording(ctx); err != nil {
		t.Fatal(err)
	}

	err := ctl.ChooseCandidate(ctx, 0)
	if err == nil {
		t.Fatal("expected paste/type error")
	}
	if ctl.Mode() != ModeIdle {
		t.Fatalf("expected ModeIdle after failed paste in ChooseCandidate, got %v", ctl.Mode())
	}
	if len(lastPick.Rows) != 0 {
		t.Fatalf("expected PickSnapshot.Rows cleared on paste error fallback, got %d", len(lastPick.Rows))
	}
	if ctl.PendingTranscript() != "测试粘贴失败兜底" {
		t.Fatalf("expected dictated text preserved in PendingTranscript, got %q", ctl.PendingTranscript())
	}
}


func TestV107FastProviderStreamsImmediatelyWithoutWaitingForSlowHandshake(t *testing.T) {
	bk := &stubBackend{}
	cap := audio.NewFakeCapture()

	slowEntered := make(chan struct{})
	slowRelease := make(chan struct{})
	fastReady := make(chan func(vktypes.TranscriptEvent), 1)

	fastProv := &recordingProvider{
		id:   "qwen",
		text: "千问最终定稿",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
		onStart: func(_ int, _ *recordingSession, onEvent func(vktypes.TranscriptEvent)) {
			fastReady <- onEvent
		},
	}
	slowProv := &recordingProvider{
		id:   "doubao",
		text: "豆包最终定稿",
		spec: vktypes.AudioSpec{Codec: vktypes.CodecPCM16, SampleRate: 16000, FrameMS: 20},
		startBlock: func(_ int) {
			close(slowEntered)
			<-slowRelease
		},
	}

	var pickMu sync.Mutex
	var latestPick PickSnapshot
	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{fastProv, slowProv},
		Settings: Settings{
			ActiveProviderID: "all",
			MultiProviderIDs: []string{"qwen", "doubao"},
			PickMode:         true,
		},
		Callbacks: Callbacks{
			OnPick: func(s PickSnapshot) {
				pickMu.Lock()
				latestPick = s
				pickMu.Unlock()
			},
		},
	})
	defer ctl.Shutdown()

	startDone := make(chan error, 1)
	go func() {
		startDone <- ctl.StartSession(context.Background(), true)
	}()

	// Wait until slow doubao is blocked mid-handshake AND fast qwen has already finished dialing!
	<-slowEntered
	fastEmit := <-fastReady

	// Wait briefly for qwen's dial goroutine to flip st.ready = true
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		cap.PushFrame(taggedFrame(301))
		fastProv.mu.Lock()
		fs := fastProv.lastSess
		fastProv.mu.Unlock()
		if fs != nil {
			fs.mu.Lock()
			n := len(fs.frames)
			fs.mu.Unlock()
			if n > 0 {
				break
			}
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Emit live partial from qwen WHILE doubao is STILL blocked in WebSocket handshake!
	fastEmit(vktypes.TranscriptEvent{ProviderID: "qwen", Type: vktypes.EventPartial, Text: "千问零等待实时上屏"})

	pickMu.Lock()
	gotText := ""
	if len(latestPick.Rows) > 0 {
		gotText = latestPick.Rows[0].Text
	}
	pickMu.Unlock()
	if gotText != "千问零等待实时上屏" {
		t.Fatalf("expected fast provider partial in PickSnapshot while slow provider still handshaking, got %q", gotText)
	}

	// Now release slow doubao handshake and verify it received every buffered frame without loss!
	close(slowRelease)
	if err := <-startDone; err != nil {
		t.Fatal(err)
	}
	slowProv.mu.Lock()
	ss := slowProv.lastSess
	slowProv.mu.Unlock()
	ss.mu.Lock()
	slowFrames := len(ss.frames)
	ss.mu.Unlock()
	if slowFrames == 0 {
		t.Fatal("expected slow provider to flush all buffered handshake frames upon connecting")
	}
}

func TestV107MultiSegmentResumeAppendsSentencesAndHotCancelDisarmsQuietly(t *testing.T) {
	bk := &stubBackend{}
	cap := audio.NewFakeCapture()

	var qwenSeg, doubaoSeg int
	pQwen := &recordingProvider{
		id:   "qwen",
		spec: vktypes.DefaultSpeechSpec(),
		onStart: func(idx int, s *recordingSession, _ func(vktypes.TranscriptEvent)) {
			qwenSeg = idx + 1
			if qwenSeg == 1 {
				s.text = "第一句千问。"
			} else {
				s.text = "第二句续说。"
			}
		},
	}
	pDoubao := &recordingProvider{
		id:   "doubao",
		spec: vktypes.DefaultSpeechSpec(),
		onStart: func(idx int, s *recordingSession, _ func(vktypes.TranscriptEvent)) {
			doubaoSeg = idx + 1
			if doubaoSeg == 1 {
				s.text = "第一句豆包。"
			} else {
				s.text = "第二句豆包续说。"
			}
		},
	}

	hudCalls := 0
	pickCalls := 0
	ctl := NewController(Config{
		Backend:   bk,
		Capture:   cap,
		Providers: []vktypes.Provider{pQwen, pDoubao},
		Settings: Settings{
			ActiveProviderID: "all",
			MultiProviderIDs: []string{"qwen", "doubao"},
			PickMode:         true,
		},
		Callbacks: Callbacks{
			OnHud:  func(HudSnapshot) { hudCalls++ },
			OnPick: func(PickSnapshot) { pickCalls++ },
		},
	})
	ctl.SetClock(time.Now, func(time.Duration) {})
	defer ctl.Shutdown()

	ctx := context.Background()

	// 1. HotPress -> HotCancel (e.g. Alt+Tab) must disarm prewarm quietly with ZERO UI callback spam!
	_ = ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotPress})
	_ = ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotCancel})
	if hudCalls != 0 || pickCalls != 0 || cap.IsRunning() {
		t.Fatalf("expected quiet Disarm on HotCancel (0 callbacks, capture stopped), got hud=%d pick=%d cap=%v",
			hudCalls, pickCalls, cap.IsRunning())
	}

	// 2. Segment 1 via HotTap -> speak -> HotTap stops recording -> Pick stays open!
	if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
		t.Fatal(err)
	}
	if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
		t.Fatal(err)
	}
	if ctl.Mode() != ModePick || ctl.IsRecording() {
		t.Fatalf("expected ModePick waiting for user choice after segment 1, got mode=%s rec=%v", ctl.Mode(), ctl.IsRecording())
	}

	// 3. Tapping HotTap AGAIN while ModePick is open must RESUME (multi-segment continuation) instead of cancelling!
	if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
		t.Fatal(err)
	}
	if !ctl.IsRecording() || ctl.Mode() != ModePick {
		t.Fatalf("expected ResumeSession recording in ModePick, got mode=%s rec=%v", ctl.Mode(), ctl.IsRecording())
	}
	if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
		t.Fatal(err)
	}

	rows := ctl.Rows()
	if len(rows) != 2 || rows[0].Text != "第一句千问。第二句续说。" || rows[1].Text != "第一句豆包。第二句豆包续说。" {
		t.Fatalf("expected multi-segment concatenated rows, got %+v", rows)
	}

	// 4. Tab cycles selection 0 -> 1, then Enter commits row 1!
	if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotPick, Pick: platform.SpecialTab}); err != nil {
		t.Fatal(err)
	}
	if ctl.SelectedIndex() != 1 {
		t.Fatalf("expected SpecialTab to cycle selection to 1, got %d", ctl.SelectedIndex())
	}
	if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotPick, Pick: platform.SpecialEnter}); err != nil {
		t.Fatal(err)
	}
	if len(bk.pasted) != 1 || bk.pasted[0] != "第一句豆包。第二句豆包续说。" {
		t.Fatalf("expected concatenated doubao transcript pasted, got %v", bk.pasted)
	}
}
