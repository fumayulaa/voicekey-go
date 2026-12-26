package controller

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/audio"
	"github.com/fumayulaa/voicekey-go/internal/platform"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

func TestLAB3856CancelVsFinalInterleaving(t *testing.T) {
	t.Run("streamingCancelBeforeFinalCommit", func(t *testing.T) {
		var c *Controller
		armed := false
		var outcomes []UtteranceOutcome
		var hudSnaps []HudSnapshot
		var mu sync.Mutex
		r := newReviewRig3852(t, true, Callbacks{
			OnPick: func(s PickSnapshot) {
				if armed && s.Mode == ModeSingle {
					armed = false
					c.CancelSession()
				}
			},
			OnUtterance: func(o UtteranceOutcome) {
				mu.Lock()
				outcomes = append(outcomes, o)
				mu.Unlock()
			},
			OnHud: func(s HudSnapshot) {
				mu.Lock()
				hudSnaps = append(hudSnaps, s)
				mu.Unlock()
			},
		})
		c = r.c
		r.partial("开会")
		r.stop(t)
		typedBeforeFinal := r.b.typed
		backspBeforeFinal := r.b.backsp

		armed = true
		r.p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "开会改稿。"})

		if r.b.typed != typedBeforeFinal || r.b.backsp != backspBeforeFinal {
			t.Fatalf("cancelled final still mutated target editor: typed=%q (was %q), backsp=%d (was %d)",
				r.b.typed, typedBeforeFinal, r.b.backsp, backspBeforeFinal)
		}
		if r.c.LastTranscript() != "" {
			t.Fatalf("cancelled final mutated LastTranscript=%q", r.c.LastTranscript())
		}
		mu.Lock()
		gotOutcomes := append([]UtteranceOutcome(nil), outcomes...)
		lastHud := hudSnaps[len(hudSnaps)-1]
		mu.Unlock()
		if len(gotOutcomes) != 1 || gotOutcomes[0].Status != "cancelled" {
			t.Fatalf("expected single cancelled outcome, got %+v", gotOutcomes)
		}
		if lastHud.Mode != ModeIdle || lastHud.Recording || lastHud.Processing || lastHud.PendingConfirm {
			t.Fatalf("expected idle HUD after cancel, got %+v", lastHud)
		}
	})

	t.Run("cancelDuringChooseCandidateFocusDelay", func(t *testing.T) {
		bk := &stubBackend{}
		capDev := audio.NewFakeCapture()
		p1 := &stubProvider{id: "a", name: "A", text: "候选甲", spec: vktypes.DefaultSpeechSpec()}
		p2 := &stubProvider{id: "b", name: "B", text: "候选乙", spec: vktypes.DefaultSpeechSpec()}

		var ctl *Controller
		var chosenCalls int
		var outcomes []string
		ctl = NewController(Config{
			Backend:   bk,
			Capture:   capDev,
			Providers: []vktypes.Provider{p1, p2},
			Settings: Settings{
				PickMode:         true,
				MultiProviderIDs: []string{"a", "b"},
			},
			Callbacks: Callbacks{
				OnCandidateChosen: func(_, _ string) { chosenCalls++ },
				OnUtterance:       func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
			},
		})
		ctl.SetClock(time.Now, func(d time.Duration) {
			// Cancel right in the middle of FocusRestoreDelay before paste.
			ctl.CancelSession()
		})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if err := ctl.StopRecording(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := ctl.ChooseCandidate(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if chosenCalls != 0 || len(bk.pasted) != 0 || ctl.LastTranscript() != "" {
			t.Fatalf("cancelled candidate escaped: chosen=%d pasted=%v last=%q", chosenCalls, bk.pasted, ctl.LastTranscript())
		}
		if len(outcomes) != 1 || outcomes[0] != "cancelled" {
			t.Fatalf("expected single cancelled outcome, got %v", outcomes)
		}
	})

	t.Run("duplicateFinalAndStaleCallbacksIgnored", func(t *testing.T) {
		var outcomes []string
		r := newReviewRig3852(t, false, Callbacks{
			OnUtterance: func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
		})
		gen1Sess := r.p.lastSess
		r.stop(t)
		gen1Sess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "第一句"})
		// Duplicate Final from same gen/seg must be ignored.
		gen1Sess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "第一句重复"})

		if len(r.b.pasted) != 1 || r.b.pasted[0] != "第一句" {
			t.Fatalf("duplicate final pasted twice: %v", r.b.pasted)
		}
		if len(outcomes) != 1 || outcomes[0] != "committed" {
			t.Fatalf("duplicate final emitted extra outcomes: %v", outcomes)
		}

		// Start gen 2 and fire stale partial/final/error from gen 1 -> must not touch gen 2.
		if err := r.c.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		gen1Sess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventPartial, Text: "旧临时稿"})
		gen1Sess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventError, Message: "旧错误"})
		gen1Sess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "旧终稿"})

		if r.c.Mode() != ModeSingle || !r.c.IsRecording() {
			t.Fatalf("stale gen1 events disrupted gen2: mode=%s rec=%v", r.c.Mode(), r.c.IsRecording())
		}
		if got := r.c.Rows()[0].Text; got != "" {
			t.Fatalf("stale gen1 callback polluted gen2 row text: %q", got)
		}
	})

	t.Run("concurrentCancelAndFinalSingleWinner", func(t *testing.T) {
		for i := 0; i < 50; i++ {
			var mu sync.Mutex
			var outcomes []string
			r := newReviewRig3852(t, false, Callbacks{
				OnUtterance: func(o UtteranceOutcome) {
					mu.Lock()
					outcomes = append(outcomes, o.Status)
					mu.Unlock()
				},
			})
			r.stop(t)
			sess := r.p.lastSess

			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				r.c.CancelSession()
			}()
			go func() {
				defer wg.Done()
				<-start
				sess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "并发句子"})
			}()
			close(start)
			wg.Wait()

			mu.Lock()
			got := append([]string(nil), outcomes...)
			mu.Unlock()
			r.b.mu.Lock()
			pasted := append([]string(nil), r.b.pasted...)
			r.b.mu.Unlock()

			if len(got) != 1 {
				t.Fatalf("iter %d: expected exactly 1 terminal outcome, got %v (pasted=%v)", i, got, pasted)
			}
			switch got[0] {
			case "cancelled":
				if len(pasted) != 0 || r.c.LastTranscript() != "" {
					t.Fatalf("iter %d: cancelled winner still committed: pasted=%v last=%q", i, pasted, r.c.LastTranscript())
				}
			case "committed":
				if len(pasted) != 1 || pasted[0] != "并发句子" || r.c.LastTranscript() != "并发句子" {
					t.Fatalf("iter %d: committed winner inconsistent: pasted=%v last=%q", i, pasted, r.c.LastTranscript())
				}
			default:
				t.Fatalf("iter %d: unexpected outcome %q", i, got[0])
			}
		}
	})

	t.Run("cancelSessionIfGenAtomicSkipsNewGen", func(t *testing.T) {
		r := newReviewRig3852(t, false, Callbacks{})
		r.stop(t)
		r.c.mu.Lock()
		oldGen := r.c.gen
		r.c.mu.Unlock()

		// Old session completes and new session starts.
		r.p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "旧句"})
		if err := r.c.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if r.c.cancelSessionIfGen(oldGen, true) {
			t.Fatal("cancelSessionIfGen must not cancel a newer generation")
		}
		if r.c.Mode() != ModeSingle || !r.c.IsRecording() {
			t.Fatalf("new generation was disrupted by stale cancelSessionIfGen: mode=%s rec=%v", r.c.Mode(), r.c.IsRecording())
		}
	})

	t.Run("hardTimeoutVsLateFinalAndStaleToastNeverHidesNewSession", func(t *testing.T) {
		var mu sync.Mutex
		var outcomes []UtteranceOutcome
		var huds []HudSnapshot
		p := &recordingProvider{id: "local", spec: vktypes.DefaultSpeechSpec()}
		mic := audio.NewFakeCapture()
		bk := &stubBackend{}
		s := DefaultSettings()
		s.ActiveProviderID = p.id
		s.StreamTyping = false
		s.PostStopTimeout = 30 * time.Millisecond
		s.ToastDuration = 80 * time.Millisecond

		ctl := NewController(Config{
			Backend:   bk,
			Capture:   mic,
			Providers: []vktypes.Provider{p},
			Settings:  s,
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) {
					mu.Lock()
					outcomes = append(outcomes, o)
					mu.Unlock()
				},
				OnHud: func(snap HudSnapshot) {
					mu.Lock()
					huds = append(huds, snap)
					mu.Unlock()
				},
			},
		})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		gen1Sess := p.lastSess
		if err := ctl.StopRecording(context.Background()); err != nil {
			t.Fatal(err)
		}

		// Wait for hard timeout to settle gen1.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if ctl.Mode() == ModeIdle {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if ctl.Mode() != ModeIdle {
			t.Fatalf("expected ModeIdle after hard timeout, got %s", ctl.Mode())
		}

		// Late Final after timeout must be ignored.
		gen1Sess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "超时后迟到终稿"})
		if len(bk.pasted) != 0 {
			t.Fatalf("late final after timeout pasted: %v", bk.pasted)
		}

		// Start gen2 while gen1's toast timer is still armed; when gen1's toast timer expires,
		// it must NOT emit an idle HUD that hides gen2!
		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(120 * time.Millisecond)

		mu.Lock()
		lastHud := huds[len(huds)-1]
		gotOutcomes := append([]UtteranceOutcome(nil), outcomes...)
		mu.Unlock()
		if lastHud.Mode != ModeSingle || !lastHud.Recording {
			t.Fatalf("stale toast timer clobbered gen2 HUD: %+v", lastHud)
		}
		if len(gotOutcomes) != 1 || gotOutcomes[0].Status != "failed" || gotOutcomes[0].ErrorCode != "timeout" {
			t.Fatalf("expected single failed/timeout outcome, got %+v", gotOutcomes)
		}
	})
}

func TestLAB3856SilenceAndPostStopBehavior(t *testing.T) {
	t.Run("lowVolumeSpeechUsesTranscriptProgress", func(t *testing.T) {
		r := newReviewRig3852(t, true, Callbacks{})
		stoppedMS := 0
		for ms := 20; ms <= 5000; ms += 20 {
			r.now = r.now.Add(20 * time.Millisecond)
			if ms == 600 {
				r.partial("轻声")
			} else if ms == 1400 {
				r.partial("轻声说话")
			}
			// Below SpeechLevelThreshold (0.3) the entire time.
			r.mic.PushLevel(0.1)
			if !r.c.IsRecording() {
				stoppedMS = ms
				break
			}
		}
		if stoppedMS != 2900 {
			t.Fatalf("expected low-volume speech to stop at 2900ms (1400+1500), got %d ms", stoppedMS)
		}
	})

	t.Run("pureSilenceHitsNoSpeechTimeout", func(t *testing.T) {
		r := newReviewRig3852(t, true, Callbacks{})
		stoppedMS := 0
		for ms := 20; ms <= 9000; ms += 20 {
			r.now = r.now.Add(20 * time.Millisecond)
			r.mic.PushLevel(0)
			if !r.c.IsRecording() {
				stoppedMS = ms
				break
			}
		}
		if stoppedMS != 8000 {
			t.Fatalf("expected pure silence to stop at 8000ms NoSpeechTimeout, got %d ms", stoppedMS)
		}
	})

	t.Run("postStopFocusChangeHoldsPendingAndRecoversPasteFailure", func(t *testing.T) {
		bk := &inspectableBackend{
			frontApp: platform.FrontApp{
				Name:        "Editor",
				PID:         4001,
				Handle:      0x4001,
				FocusHandle: 0xD1,
				HasCaret:    true,
			},
		}
		mic := audio.NewFakeCapture()
		prov := &recordingProvider{id: "doubao", spec: vktypes.DefaultSpeechSpec()}
		var processing []string
		var lastHud HudSnapshot
		s := DefaultSettings()
		s.ActiveProviderID = "doubao"
		s.StreamTyping = true
		s.FocusChangeAction = FocusChangeConfirm
		ctl := NewController(Config{
			Backend:   bk,
			Capture:   mic,
			Providers: []vktypes.Provider{prov},
			Settings:  s,
			Callbacks: Callbacks{
				OnHud: func(snap HudSnapshot) {
					lastHud = snap
					if snap.Processing {
						processing = append(processing, snap.Text)
					}
				},
			},
		})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		// Live partial streams into target editor normally.
		prov.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventPartial, Text: "开会"})
		if bk.typed != "开会" {
			t.Fatalf("expected live streaming to type '开会', got %q", bk.typed)
		}

		// Stop recording -> post-stop partials freeze HUD and editor.
		if err := ctl.StopRecording(context.Background()); err != nil {
			t.Fatal(err)
		}
		prov.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventPartial, Text: "开汇"})
		prov.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventPartial, Text: "开会讨论"})
		if bk.backsp != 0 || bk.typed != "开会" {
			t.Fatalf("post-stop partials mutated editor: backsp=%d typed=%q", bk.backsp, bk.typed)
		}
		if len(processing) != 1 || processing[0] != "开会" {
			t.Fatalf("expected frozen processing preview [开会], got %q", processing)
		}

		// User switches focus after stop, before Final arrives.
		bk.mu.Lock()
		bk.frontApp.FocusHandle = 0xD2
		bk.mu.Unlock()

		prov.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "开会讨论。"})
		if bk.backsp != 0 {
			t.Fatalf("focus-changed final must not backspace in new control, got backsp=%d", bk.backsp)
		}
		if ctl.PendingTranscript() != "开会讨论。" || !lastHud.PendingConfirm || lastHud.Err != FocusChangedWarning {
			t.Fatalf("expected pending confirmation for '开会讨论。', got pending=%q hud=%+v", ctl.PendingTranscript(), lastHud)
		}

		// Paste failure retains pending text; retry succeeds.
		bk.mu.Lock()
		bk.pasteErr = errors.New("clipboard locked")
		bk.typeErr = errors.New("uipi blocked")
		bk.mu.Unlock()
		if err := ctl.ConfirmPendingCommit(context.Background()); err == nil {
			t.Fatal("expected error on paste failure")
		}
		if ctl.PendingTranscript() != "开会讨论。" {
			t.Fatalf("pending text lost on paste failure: %q", ctl.PendingTranscript())
		}

		bk.mu.Lock()
		bk.pasteErr = nil
		bk.typeErr = nil
		bk.mu.Unlock()
		if err := ctl.ConfirmPendingCommit(context.Background()); err != nil {
			t.Fatalf("retry ConfirmPendingCommit failed: %v", err)
		}
		if ctl.PendingTranscript() != "" || len(bk.pasted) != 1 || bk.pasted[0] != "开会讨论。" {
			t.Fatalf("expected recovered paste '开会讨论。', got pending=%q pasted=%v", ctl.PendingTranscript(), bk.pasted)
		}
	})

	t.Run("postStopEmptyFinalFallsBackToCachedPartial", func(t *testing.T) {
		r := newReviewRig3852(t, true, Callbacks{})
		r.partial("开会")
		r.stop(t)
		r.partial("开会讨论")
		// Empty final must fall back to the cached post-stop partial and converge once.
		r.p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: ""})
		if r.c.Mode() != ModeIdle || r.c.LastTranscript() != "开会讨论" {
			t.Fatalf("empty final failed to fall back to cached partial: mode=%s last=%q", r.c.Mode(), r.c.LastTranscript())
		}
		if r.b.typed != "开会讨论" {
			t.Fatalf("expected editor converged to '开会讨论', got %q", r.b.typed)
		}
	})
}

func TestLAB3856QuickRestartPrerollAndPickResume(t *testing.T) {
	t.Run("singleStoppingHotPressPreservesPrerollOnRestart", func(t *testing.T) {
		r := newReviewRig3852(t, false, Callbacks{})
		r.partial("旧句")
		r.stop(t)

		// HotPress during stopping single must preserve IsStopping and capture preroll frames.
		if err := r.c.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotPress}); err != nil {
			t.Fatal(err)
		}
		if !r.c.IsStopping() {
			t.Fatal("HotPress clobbered IsStopping()")
		}
		r.mic.PushFrame(taggedFrame(701))
		r.mic.PushFrame(taggedFrame(702))

		if err := r.c.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotTap}); err != nil {
			t.Fatal(err)
		}
		r.partial("新句")
		if got := r.c.Rows()[0].Text; got != "新句" {
			t.Fatalf("expected fresh session '新句', got %q", got)
		}

		r.p.mu.Lock()
		newSess := r.p.lastSess
		r.p.mu.Unlock()
		newSess.mu.Lock()
		frames := append([]vktypes.EncodedFrame(nil), newSess.frames...)
		newSess.mu.Unlock()
		if len(frames) < 2 || frames[0].PCM16[0] != 701 || frames[1].PCM16[0] != 702 {
			t.Fatalf("expected preroll frames [701, 702] preserved across stopping->restart, got %d frames", len(frames))
		}
	})

	t.Run("singleStoppingHotPressThenHotCancelKeepsStopping", func(t *testing.T) {
		r := newReviewRig3852(t, false, Callbacks{})
		r.partial("旧句")
		r.stop(t)

		_ = r.c.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotPress})
		if !r.c.IsStopping() {
			t.Fatal("HotPress cleared IsStopping()")
		}
		_ = r.c.HandleHotEvent(context.Background(), platform.HotEvent{Kind: platform.HotCancel})
		if !r.c.IsStopping() || r.c.Mode() != ModeSingle {
			t.Fatalf("HotCancel/Disarm wiped phaseStopping: stopping=%v mode=%s", r.c.IsStopping(), r.c.Mode())
		}
		r.p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "旧句完整。"})
		if r.c.Mode() != ModeIdle || len(r.b.pasted) != 1 || r.b.pasted[0] != "旧句完整。" {
			t.Fatalf("stopping session failed to commit after HotPress+HotCancel: mode=%s pasted=%v", r.c.Mode(), r.b.pasted)
		}
	})

	t.Run("pickModeHotPressResumePreservesPrerollAndAppends", func(t *testing.T) {
		bk := &stubBackend{}
		capDev := audio.NewFakeCapture()
		p1 := &recordingProvider{
			id:   "qwen",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(idx int, s *recordingSession, _ func(vktypes.TranscriptEvent)) {
				if idx == 0 {
					s.text = "第一段。"
				} else {
					s.text = "第二段。"
				}
			},
		}
		p2 := &recordingProvider{
			id:   "doubao",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(idx int, s *recordingSession, _ func(vktypes.TranscriptEvent)) {
				if idx == 0 {
					s.text = "甲一。"
				} else {
					s.text = "甲二。"
				}
			},
		}
		ctl := NewController(Config{
			Backend:   bk,
			Capture:   capDev,
			Providers: []vktypes.Provider{p1, p2},
			Settings: Settings{
				ActiveProviderID: "all",
				MultiProviderIDs: []string{"qwen", "doubao"},
				PickMode:         true,
			},
		})
		ctl.SetClock(time.Now, func(time.Duration) {})
		defer ctl.Shutdown()

		ctx := context.Background()
		if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
			t.Fatal(err)
		}
		if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
			t.Fatal(err)
		}
		if ctl.Mode() != ModePick || ctl.IsRecording() {
			t.Fatalf("expected ModePick waiting after seg1, got mode=%s rec=%v", ctl.Mode(), ctl.IsRecording())
		}

		// HotPress prewarms preroll frames, then HotTap resumes Pick (appending segment 2).
		_ = ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotPress})
		capDev.PushFrame(taggedFrame(801))
		capDev.PushFrame(taggedFrame(802))
		if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
			t.Fatal(err)
		}
		if err := ctl.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap}); err != nil {
			t.Fatal(err)
		}

		rows := ctl.Rows()
		if len(rows) != 2 || rows[0].Text != "第一段。第二段。" || rows[1].Text != "甲一。甲二。" {
			t.Fatalf("expected Pick resume concatenated rows, got %+v", rows)
		}
		p1.mu.Lock()
		seg2Sess := p1.sessions[1]
		p1.mu.Unlock()
		seg2Sess.mu.Lock()
		seg2Frames := append([]vktypes.EncodedFrame(nil), seg2Sess.frames...)
		seg2Sess.mu.Unlock()
		if len(seg2Frames) < 2 || seg2Frames[0].PCM16[0] != 801 || seg2Frames[1].PCM16[0] != 802 {
			t.Fatalf("expected Pick resume to preserve preroll [801, 802], got %d frames", len(seg2Frames))
		}
	})
}

type blockingSession struct {
	mu           sync.Mutex
	frames       []vktypes.EncodedFrame
	onEvent      func(vktypes.TranscriptEvent)
	onFinish     func(ctx context.Context, s *blockingSession) error
	canceled     atomic.Bool
	cancelSignal chan struct{}
	cancelOnce   sync.Once
}

func (s *blockingSession) PushFrame(_ context.Context, f vktypes.EncodedFrame) error {
	s.mu.Lock()
	s.frames = append(s.frames, f)
	s.mu.Unlock()
	return nil
}

func (s *blockingSession) Finish(ctx context.Context) error {
	if s.onFinish != nil {
		return s.onFinish(ctx, s)
	}
	return nil
}

func (s *blockingSession) Cancel() error {
	s.canceled.Store(true)
	s.cancelOnce.Do(func() {
		if s.cancelSignal != nil {
			close(s.cancelSignal)
		}
	})
	return nil
}

type blockingProvider struct {
	id      string
	spec    vktypes.AudioSpec
	onStart func(ctx context.Context, idx int, onEvent func(vktypes.TranscriptEvent)) (*blockingSession, error)
	mu      sync.Mutex
	count   int
}

func (p *blockingProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      p.id,
		Name:    p.id,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "asr",
		Audio:   p.spec,
	}
}
func (p *blockingProvider) Init(map[string]any, string) error        { return nil }
func (p *blockingProvider) Prewarm(context.Context) error            { return nil }
func (p *blockingProvider) VerifyAuth(context.Context, string) error { return nil }
func (p *blockingProvider) Close() error                             { return nil }
func (p *blockingProvider) StartSession(ctx context.Context, _ string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	p.mu.Lock()
	idx := p.count
	p.count++
	p.mu.Unlock()
	return p.onStart(ctx, idx, onEvent)
}

// startFIFOQueue mimics main.go's strict single-goroutine FIFO hotkey dispatch loop.
func startFIFOQueue(t *testing.T, ctl *Controller) func(ev platform.HotEvent) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	type req struct {
		ev   platform.HotEvent
		done chan struct{}
	}
	ch := make(chan req, 32)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		for {
			select {
			case <-ctx.Done():
				return
			case r := <-ch:
				_ = ctl.HandleHotEvent(ctx, r.ev)
				close(r.done)
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		ctl.Shutdown()
		<-loopDone
	})
	return func(ev platform.HotEvent) {
		t.Helper()
		done := make(chan struct{})
		ch <- req{ev: ev, done: done}
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("FIFO hotkey queue blocked on %v", ev.Kind)
		}
	}
}

func TestLAB3856AsyncSlowProviderResponsiveness(t *testing.T) {
	t.Run("slowHandshakeHotReleaseStopsImmediatelyAndFlushesThenFinishes", func(t *testing.T) {
		hsEntered := make(chan struct{})
		hsRelease := make(chan struct{})
		finishCalled := make(chan struct{})
		committed := make(chan UtteranceOutcome, 1)

		var sessRef *blockingSession
		prov := &blockingProvider{
			id:   "slow",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(ctx context.Context, _ int, onEvent func(vktypes.TranscriptEvent)) (*blockingSession, error) {
				close(hsEntered)
				<-hsRelease
				s := &blockingSession{
					onEvent: onEvent,
					onFinish: func(_ context.Context, bs *blockingSession) error {
						close(finishCalled)
						bs.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "慢握手成功"})
						return nil
					},
				}
				sessRef = s
				return s, nil
			},
		}
		bk := &stubBackend{}
		capDev := audio.NewFakeCapture()
		ctl := NewController(Config{
			Backend:         bk,
			Capture:         capDev,
			Providers:       []vktypes.Provider{prov},
			Settings:        Settings{ActiveProviderID: "slow"},
			AsyncProviderIO: true,
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) {
					committed <- o
				},
			},
		})
		send := startFIFOQueue(t, ctl)

		send(platform.HotEvent{Kind: platform.HotLongPress})
		<-hsEntered
		capDev.PushFrame(taggedFrame(901))

		// HotRelease MUST NOT wait for slow handshake!
		send(platform.HotEvent{Kind: platform.HotRelease})
		if ctl.IsRecording() || !ctl.IsStopping() {
			t.Fatalf("expected immediate stopping state during slow handshake, rec=%v stopping=%v", ctl.IsRecording(), ctl.IsStopping())
		}

		// Release handshake: buffered frame 901 flushes, Finish fires, final commits.
		close(hsRelease)
		select {
		case <-finishCalled:
		case <-time.After(time.Second):
			t.Fatal("expected Finish after slow handshake flushed")
		}
		select {
		case out := <-committed:
			if out.Status != "committed" || out.Text != "慢握手成功" {
				t.Fatalf("unexpected outcome: %+v", out)
			}
		case <-time.After(time.Second):
			t.Fatal("expected committed utterance outcome")
		}
		sessRef.mu.Lock()
		frameCount := len(sessRef.frames)
		var firstTag int16
		if frameCount > 0 {
			firstTag = sessRef.frames[0].PCM16[0]
		}
		sessRef.mu.Unlock()
		if frameCount != 1 || firstTag != 901 {
			t.Fatalf("expected buffered frame [901] flushed before Finish, got count=%d tag=%d", frameCount, firstTag)
		}
	})

	t.Run("slowHandshakeHotEscapeCancelsImmediately", func(t *testing.T) {
		hsEntered := make(chan struct{})
		hsRelease := make(chan struct{})
		lateSessCanceled := make(chan struct{})
		outcomes := make(chan UtteranceOutcome, 4)

		prov := &blockingProvider{
			id:   "slow",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(_ context.Context, _ int, onEvent func(vktypes.TranscriptEvent)) (*blockingSession, error) {
				close(hsEntered)
				// Deliberately ignore ctx to test late return after CancelSession.
				<-hsRelease
				return &blockingSession{
					onEvent:      onEvent,
					cancelSignal: lateSessCanceled,
				}, nil
			},
		}
		bk := &stubBackend{}
		capDev := audio.NewFakeCapture()
		ctl := NewController(Config{
			Backend:         bk,
			Capture:         capDev,
			Providers:       []vktypes.Provider{prov},
			Settings:        Settings{ActiveProviderID: "slow"},
			AsyncProviderIO: true,
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) { outcomes <- o },
			},
		})
		send := startFIFOQueue(t, ctl)

		send(platform.HotEvent{Kind: platform.HotLongPress})
		<-hsEntered

		// HotEscape MUST return immediately and move controller to ModeIdle.
		send(platform.HotEvent{Kind: platform.HotEscape})
		if ctl.Mode() != ModeIdle || ctl.IsRecording() || ctl.IsStopping() {
			t.Fatalf("expected ModeIdle immediately after Esc during slow handshake, mode=%s rec=%v stop=%v",
				ctl.Mode(), ctl.IsRecording(), ctl.IsStopping())
		}

		// Now unblock slow handshake; returned session must be cancelled immediately.
		close(hsRelease)
		select {
		case <-lateSessCanceled:
		case <-time.After(time.Second):
			t.Fatal("late session returned after CancelSession was not cancelled")
		}
		out := <-outcomes
		if out.Status != "cancelled" {
			t.Fatalf("expected cancelled outcome, got %+v", out)
		}
	})

	t.Run("slowFinishHotEscapeCancelsImmediately", func(t *testing.T) {
		finishEntered := make(chan struct{})
		finishRelease := make(chan struct{})
		finishDone := make(chan struct{})
		ctxCanceled := make(chan struct{})
		var mu sync.Mutex
		var outcomes []string

		prov := &blockingProvider{
			id:   "slowfin",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(_ context.Context, _ int, onEvent func(vktypes.TranscriptEvent)) (*blockingSession, error) {
				return &blockingSession{
					onEvent: onEvent,
					onFinish: func(ctx context.Context, bs *blockingSession) error {
						defer close(finishDone)
						close(finishEntered)
						select {
						case <-ctx.Done():
							close(ctxCanceled)
						case <-time.After(time.Second):
						}
						<-finishRelease
						// Simulate a late EventFinal arriving after cancel.
						bs.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "已取消的迟到结果"})
						return nil
					},
				}, nil
			},
		}
		bk := &stubBackend{}
		capDev := audio.NewFakeCapture()
		ctl := NewController(Config{
			Backend:         bk,
			Capture:         capDev,
			Providers:       []vktypes.Provider{prov},
			Settings:        Settings{ActiveProviderID: "slowfin"},
			AsyncProviderIO: true,
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) {
					mu.Lock()
					outcomes = append(outcomes, o.Status)
					mu.Unlock()
				},
			},
		})
		send := startFIFOQueue(t, ctl)

		send(platform.HotEvent{Kind: platform.HotLongPress})
		// Wait until slot is dialed and ready before stopping.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			ctl.mu.Lock()
			ready := len(ctl.sessions) == 1 && ctl.sessions[0].stream != nil && ctl.sessions[0].stream.ready
			ctl.mu.Unlock()
			if ready {
				break
			}
			time.Sleep(time.Millisecond)
		}

		// HotRelease returns immediately while Finish blocks asynchronously.
		send(platform.HotEvent{Kind: platform.HotRelease})
		<-finishEntered
		if !ctl.IsStopping() {
			t.Fatal("expected IsStopping() while Finish is in flight")
		}

		// HotEscape MUST NOT be blocked behind Finish!
		send(platform.HotEvent{Kind: platform.HotEscape})
		if ctl.Mode() != ModeIdle {
			t.Fatalf("expected ModeIdle immediately after Esc during slow Finish, got %s", ctl.Mode())
		}
		select {
		case <-ctxCanceled:
		case <-time.After(time.Second):
			t.Fatal("expected Finish ctx to be cancelled on Esc")
		}

		close(finishRelease)
		<-finishDone

		bk.mu.Lock()
		pasted := append([]string(nil), bk.pasted...)
		bk.mu.Unlock()
		mu.Lock()
		gotOutcomes := append([]string(nil), outcomes...)
		mu.Unlock()
		if len(pasted) != 0 || len(gotOutcomes) != 1 || gotOutcomes[0] != "cancelled" {
			t.Fatalf("late final after slow-finish Esc escaped: pasted=%v outcomes=%v", pasted, gotOutcomes)
		}
	})

	t.Run("slowFinishQuickRestartStartsFreshSession", func(t *testing.T) {
		finishEntered := make(chan struct{})
		finishRelease := make(chan struct{})
		gen2Started := make(chan func(vktypes.TranscriptEvent), 1)
		var mu sync.Mutex
		var outcomes []UtteranceOutcome

		prov := &blockingProvider{
			id:   "slowfin2",
			spec: vktypes.DefaultSpeechSpec(),
			onStart: func(_ context.Context, idx int, onEvent func(vktypes.TranscriptEvent)) (*blockingSession, error) {
				if idx == 0 {
					return &blockingSession{
						onEvent: onEvent,
						onFinish: func(_ context.Context, bs *blockingSession) error {
							close(finishEntered)
							<-finishRelease
							bs.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "旧句不应上屏"})
							return nil
						},
					}, nil
				}
				gen2Started <- onEvent
				return &blockingSession{onEvent: onEvent}, nil
			},
		}
		bk := &stubBackend{}
		capDev := audio.NewFakeCapture()
		ctl := NewController(Config{
			Backend:         bk,
			Capture:         capDev,
			Providers:       []vktypes.Provider{prov},
			Settings:        Settings{ActiveProviderID: "slowfin2"},
			AsyncProviderIO: true,
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) {
					mu.Lock()
					outcomes = append(outcomes, o)
					mu.Unlock()
				},
			},
		})
		send := startFIFOQueue(t, ctl)

		send(platform.HotEvent{Kind: platform.HotTap})
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			ctl.mu.Lock()
			ready := len(ctl.sessions) == 1 && ctl.sessions[0].stream != nil && ctl.sessions[0].stream.ready
			ctl.mu.Unlock()
			if ready {
				break
			}
			time.Sleep(time.Millisecond)
		}

		// Stop gen1 (Finish blocks), then quickly HotPress + HotTap to start fresh gen2.
		send(platform.HotEvent{Kind: platform.HotTap})
		<-finishEntered
		send(platform.HotEvent{Kind: platform.HotPress})
		send(platform.HotEvent{Kind: platform.HotTap})

		var gen2Emit func(vktypes.TranscriptEvent)
		select {
		case gen2Emit = <-gen2Started:
		case <-time.After(time.Second):
			t.Fatal("expected gen2 to start while gen1 Finish was still blocked")
		}

		// Unblock gen1 Finish so its late Final arrives while gen2 is active.
		close(finishRelease)
		gen2Emit(vktypes.TranscriptEvent{Type: vktypes.EventPartial, Text: "全新第二句"})
		if got := ctl.Rows()[0].Text; got != "全新第二句" {
			t.Fatalf("expected gen2 row text '全新第二句', got %q", got)
		}
		gen2Emit(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "全新第二句。"})

		bk.mu.Lock()
		pasted := append([]string(nil), bk.pasted...)
		bk.mu.Unlock()
		if len(pasted) != 1 || pasted[0] != "全新第二句。" {
			t.Fatalf("expected only gen2 pasted, got %v", pasted)
		}
	})
}

type blockingTypeBackend struct {
	inspectableBackend
	typeEntered chan struct{}
	typeRelease chan struct{}
	typeOnce    sync.Once
}

func (b *blockingTypeBackend) TypeText(s string) error {
	if b.typeEntered != nil {
		b.typeOnce.Do(func() {
			close(b.typeEntered)
			<-b.typeRelease
		})
	}
	return b.inspectableBackend.TypeText(s)
}

func TestLAB3856ReviewV2CommitExclusivityAndPending(t *testing.T) {
	t.Run("pickChooseDoesNotPublishIdleBeforePaste", func(t *testing.T) {
		b := &reviewBackend3852{
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
		p1 := &stubProvider{id: "a", name: "A", text: "候选甲", spec: vktypes.DefaultSpeechSpec()}
		p2 := &stubProvider{id: "b", name: "B", text: "候选乙", spec: vktypes.DefaultSpeechSpec()}

		var idleBeforePaste atomic.Bool
		var pasteFinished atomic.Bool
		ctl := NewController(Config{
			Backend:   b,
			Capture:   audio.NewFakeCapture(),
			Providers: []vktypes.Provider{p1, p2},
			Settings: Settings{
				PickMode:         true,
				MultiProviderIDs: []string{"a", "b"},
			},
			Callbacks: Callbacks{
				OnPick: func(s PickSnapshot) {
					if s.Mode == ModeIdle && !pasteFinished.Load() {
						idleBeforePaste.Store(true)
					}
				},
			},
		})
		ctl.SetClock(time.Now, func(time.Duration) {})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if err := ctl.StopRecording(context.Background()); err != nil {
			t.Fatal(err)
		}

		chooseDone := make(chan error, 1)
		go func() {
			chooseDone <- ctl.ChooseCandidate(context.Background(), 0)
		}()
		select {
		case <-b.entered:
		case <-time.After(2 * time.Second):
			close(b.release)
			t.Fatal("Pick paste did not start")
		}

		if idleBeforePaste.Load() {
			close(b.release)
			t.Fatal("Pick published ModeIdle before PasteText completed")
		}
		// New session must be rejected while Pick commit is actively pasting!
		if err := ctl.StartSession(context.Background(), false); !errors.Is(err, ErrSessionBusy) {
			close(b.release)
			t.Fatalf("expected ErrSessionBusy during Pick paste, got %v", err)
		}
		// CancelSession during exclusive paste must not release Idle or emit a second outcome.
		ctl.CancelSession()
		if ctl.Mode() == ModeIdle {
			close(b.release)
			t.Fatal("CancelSession prematurely exposed ModeIdle during Pick paste")
		}

		pasteFinished.Store(true)
		close(b.release)
		if err := <-chooseDone; err != nil {
			t.Fatal(err)
		}
		if ctl.Mode() != ModeIdle || len(b.pasted) != 1 || b.pasted[0] != "候选甲" {
			t.Fatalf("unexpected Pick commit end state: mode=%s pasted=%v", ctl.Mode(), b.pasted)
		}
	})

	t.Run("streamingCommitBlocksNewSessionUntilFinalWriteCompletes", func(t *testing.T) {
		b := &blockingTypeBackend{
			typeEntered: make(chan struct{}),
			typeRelease: make(chan struct{}),
		}
		b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1, HasCaret: true}
		p := &recordingProvider{id: "local", spec: vktypes.DefaultSpeechSpec()}
		s := DefaultSettings()
		s.ActiveProviderID = p.id
		s.StreamTyping = true

		var idleSeenEarly atomic.Bool
		var writeDone atomic.Bool
		ctl := NewController(Config{
			Backend:   b,
			Capture:   audio.NewFakeCapture(),
			Providers: []vktypes.Provider{p},
			Settings:  s,
			Callbacks: Callbacks{
				OnPick: func(ps PickSnapshot) {
					if ps.Mode == ModeIdle && !writeDone.Load() {
						idleSeenEarly.Store(true)
					}
				},
			},
		})
		defer ctl.Shutdown()

		if err := ctl.StartSession(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if err := ctl.StopRecording(context.Background()); err != nil {
			t.Fatal(err)
		}

		finalDone := make(chan struct{})
		go func() {
			defer close(finalDone)
			p.lastSess.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "流式终稿"})
		}()

		select {
		case <-b.typeEntered:
		case <-time.After(2 * time.Second):
			close(b.typeRelease)
			t.Fatal("streaming final did not reach TypeText")
		}

		if idleSeenEarly.Load() {
			close(b.typeRelease)
			t.Fatal("streaming final published ModeIdle before TypeText completed")
		}
		if err := ctl.StartSession(context.Background(), false); !errors.Is(err, ErrSessionBusy) {
			close(b.typeRelease)
			t.Fatalf("expected ErrSessionBusy during streaming final write, got %v", err)
		}

		writeDone.Store(true)
		close(b.typeRelease)
		<-finalDone

		if ctl.Mode() != ModeIdle || b.typed != "流式终稿" {
			t.Fatalf("unexpected streaming commit state: mode=%s typed=%q", ctl.Mode(), b.typed)
		}
	})

	t.Run("pendingConfirmFailureRetryAndSameTextNewPendingProtected", func(t *testing.T) {
		b := &reviewBackend3852{
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		var mu sync.Mutex
		var outcomes []string
		ctl, old := reviewNonStream3852(t, b, Callbacks{
			OnUtterance: func(o UtteranceOutcome) {
				mu.Lock()
				outcomes = append(outcomes, o.Status)
				mu.Unlock()
			},
		})
		b.frontApp = platform.FrontApp{Name: "B", PID: 202, Handle: 202, FocusHandle: 2}
		old.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "相同待确认文本"})
		if ctl.PendingTranscript() != "相同待确认文本" {
			t.Fatalf("expected pending text, got %q", ctl.PendingTranscript())
		}

		// 1. First confirm fails paste -> must release pendingConfirming so retry or dismiss works.
		b.mu.Lock()
		b.pasteErr = errors.New("clipboard busy")
		b.typeErr = errors.New("type blocked")
		b.mu.Unlock()
		doneFail := make(chan error, 1)
		go func() { doneFail <- ctl.ConfirmPendingCommit(context.Background()) }()
		<-b.entered
		close(b.release)
		if err := <-doneFail; err == nil {
			t.Fatal("expected paste error on first ConfirmPendingCommit")
		}
		if ctl.PendingTranscript() != "相同待确认文本" {
			t.Fatalf("expected pending text retained after failed confirm, got %q", ctl.PendingTranscript())
		}

		// 2. Simulate an in-flight old confirm returning AFTER a newer identical-text pending item replaced it:
		//    old confirm (old pendingID) MUST NOT clear the new pending item!
		b.entered = make(chan struct{})
		b.release = make(chan struct{})
		b.mu.Lock()
		b.pasteErr = nil
		b.typeErr = nil
		b.mu.Unlock()

		doneOld := make(chan error, 1)
		go func() { doneOld <- ctl.ConfirmPendingCommit(context.Background()) }()
		<-b.entered

		// Replace with a brand new pending item carrying the exact same text (new pendingID).
		ctl.mu.Lock()
		ctl.setPendingLocked("相同待确认文本", "local", "B", 10, 10)
		newPID := ctl.pendingID
		ctl.mu.Unlock()

		close(b.release)
		if err := <-doneOld; err != nil {
			t.Fatalf("old confirm returned error: %v", err)
		}
		ctl.mu.Lock()
		stillSameNewPID := ctl.pendingID == newPID && ctl.pendingText == "相同待确认文本"
		ctl.mu.Unlock()
		if !stillSameNewPID {
			t.Fatal("stale confirm return cleared a newer identical-text pending transcript")
		}

		// Dismissing the new pending item now works cleanly.
		ctl.DismissPendingCommit()
		if ctl.PendingTranscript() != "" {
			t.Fatalf("expected new pending dismissed, got %q", ctl.PendingTranscript())
		}
	})
}

type restoreErrBackend struct {
	reviewBackend3852
	restoreErr error
}

func (b *restoreErrBackend) RestoreFrontApp(app platform.FrontApp) error {
	_ = b.reviewBackend3852.RestoreFrontApp(app)
	return b.restoreErr
}

func TestLAB3856ReviewV3PrewarmAndPickTarget(t *testing.T) {
	t.Run("rejectedStartDuringCommitReclaimsPrewarmAndStopsMic", func(t *testing.T) {
		ctx := context.Background()
		b := &reviewBackend3852{
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		c, old := reviewNonStream3852(t, b, Callbacks{})
		mic := c.capture.(*audio.FakeCapture)

		// Prewarm while old session is stopping, capturing preroll frame 821.
		if err := c.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotPress}); err != nil {
			t.Fatal(err)
		}
		if !mic.IsRunning() {
			t.Fatal("expected mic running after HotPress prewarm")
		}
		mic.PushFrame(taggedFrame(821))

		// Old Final enters exclusive committing phase and blocks in PasteText.
		finalDone := make(chan struct{})
		go func() {
			defer close(finalDone)
			old.onEvent(vktypes.TranscriptEvent{Type: vktypes.EventFinal, Text: "旧句提交中"})
		}()
		select {
		case <-b.entered:
		case <-time.After(2 * time.Second):
			close(b.release)
			t.Fatal("old final did not reach PasteText")
		}

		// Restart attempt during committing is rejected with ErrSessionBusy and MUST reclaim prewarm + stop mic!
		err := c.HandleHotEvent(ctx, platform.HotEvent{Kind: platform.HotTap})
		if !errors.Is(err, ErrSessionBusy) {
			close(b.release)
			t.Fatalf("expected ErrSessionBusy during commit, got %v", err)
		}
		if mic.IsRunning() {
			close(b.release)
			t.Fatal("mic remained running after rejected start during commit")
		}

		close(b.release)
		<-finalDone

		// Idle frame 822 must NOT enter the next session, nor stale preroll frame 821.
		mic.PushFrame(taggedFrame(822))
		if err := c.StartSession(ctx, false); err != nil {
			t.Fatal(err)
		}
		sess := c.sessions[0].stream.getSession().(*recordingSession)
		sess.mu.Lock()
		frames := append([]vktypes.EncodedFrame(nil), sess.frames...)
		sess.mu.Unlock()
		for _, f := range frames {
			if len(f.PCM16) > 0 && (f.PCM16[0] == 821 || f.PCM16[0] == 822) {
				t.Fatalf("next session received stale prewarm/idle frame %d", f.PCM16[0])
			}
		}
	})

	t.Run("pickRestoreErrorHoldsPendingWithoutPasteOrCommitted", func(t *testing.T) {
		b := &restoreErrBackend{restoreErr: errors.New("SetForegroundWindow denied")}
		b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
		a := &stubProvider{id: "a", name: "A", text: "候选甲", spec: vktypes.DefaultSpeechSpec()}
		d := &stubProvider{id: "b", name: "B", text: "候选乙", spec: vktypes.DefaultSpeechSpec()}
		var outcomes []string
		var chosenCalls int
		c := NewController(Config{
			Backend:   b,
			Capture:   audio.NewFakeCapture(),
			Providers: []vktypes.Provider{a, d},
			Settings: Settings{
				PickMode:                true,
				MultiProviderIDs:        []string{"a", "b"},
				ForcePasteWithoutTarget: false,
			},
			Callbacks: Callbacks{
				OnUtterance:       func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
				OnCandidateChosen: func(_, _ string) { chosenCalls++ },
			},
		})
		c.SetClock(time.Now, func(time.Duration) {})
		defer c.Shutdown()

		ctx := context.Background()
		if err := c.StartSession(ctx, false); err != nil {
			t.Fatal(err)
		}
		if err := c.StopRecording(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.ChooseCandidate(ctx, 0); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(b.pasted) != 0 || b.typed != "" || len(outcomes) != 0 || chosenCalls != 0 {
			t.Fatalf("restore error leaked paste/success: pasted=%v typed=%q outcomes=%v chosen=%d", b.pasted, b.typed, outcomes, chosenCalls)
		}
		if c.PendingTranscript() != "候选甲" || c.Mode() != ModeIdle {
			t.Fatalf("expected ModeIdle with PendingTranscript='候选甲', got mode=%s pending=%q", c.Mode(), c.PendingTranscript())
		}
	})

	t.Run("pickFocusControlChangeHoldsPending", func(t *testing.T) {
		b := &reviewBackend3852{}
		b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
		a := &stubProvider{id: "a", name: "A", text: "候选控制", spec: vktypes.DefaultSpeechSpec()}
		d := &stubProvider{id: "b", name: "B", text: "候选二", spec: vktypes.DefaultSpeechSpec()}
		var outcomes []string
		c := NewController(Config{
			Backend:   b,
			Capture:   audio.NewFakeCapture(),
			Providers: []vktypes.Provider{a, d},
			Settings: Settings{
				PickMode:                true,
				MultiProviderIDs:        []string{"a", "b"},
				ForcePasteWithoutTarget: false,
			},
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
			},
		})
		// Same PID/Handle, only child FocusHandle changes during restore delay.
		c.SetClock(time.Now, func(time.Duration) {
			b.mu.Lock()
			b.frontApp.FocusHandle = 2
			b.mu.Unlock()
		})
		defer c.Shutdown()

		ctx := context.Background()
		if err := c.StartSession(ctx, false); err != nil {
			t.Fatal(err)
		}
		if err := c.StopRecording(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.ChooseCandidate(ctx, 0); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(b.pasted) != 0 || b.typed != "" || len(outcomes) != 0 || c.PendingTranscript() != "候选控制" {
			t.Fatalf("sub-control switch leaked paste: pasted=%v typed=%q outcomes=%v pending=%q", b.pasted, b.typed, outcomes, c.PendingTranscript())
		}
	})

	t.Run("pickFocusChangeDuringOnCandidateChosenHoldsPending", func(t *testing.T) {
		b := &reviewBackend3852{}
		b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
		a := &stubProvider{id: "a", name: "A", text: "回调切窗", spec: vktypes.DefaultSpeechSpec()}
		d := &stubProvider{id: "b", name: "B", text: "候选二", spec: vktypes.DefaultSpeechSpec()}
		var outcomes []string
		c := NewController(Config{
			Backend:   b,
			Capture:   audio.NewFakeCapture(),
			Providers: []vktypes.Provider{a, d},
			Settings: Settings{
				PickMode:                true,
				MultiProviderIDs:        []string{"a", "b"},
				ForcePasteWithoutTarget: false,
			},
			Callbacks: Callbacks{
				OnCandidateChosen: func(_, _ string) {
					b.mu.Lock()
					b.frontApp = platform.FrontApp{Name: "B", PID: 202, Handle: 202, FocusHandle: 2}
					b.mu.Unlock()
				},
				OnUtterance: func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
			},
		})
		c.SetClock(time.Now, func(time.Duration) {})
		defer c.Shutdown()

		ctx := context.Background()
		if err := c.StartSession(ctx, false); err != nil {
			t.Fatal(err)
		}
		if err := c.StopRecording(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.ChooseCandidate(ctx, 0); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(b.pasted) != 0 || b.typed != "" || len(outcomes) != 0 || c.PendingTranscript() != "回调切窗" {
			t.Fatalf("OnCandidateChosen focus switch leaked paste: pasted=%v typed=%q outcomes=%v pending=%q", b.pasted, b.typed, outcomes, c.PendingTranscript())
		}
	})

	t.Run("pickForcePasteWithoutTargetAllowsPasteAfterFocusChange", func(t *testing.T) {
		b := &restoreErrBackend{restoreErr: errors.New("restore failed")}
		b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
		a := &stubProvider{id: "a", name: "A", text: "强制粘贴", spec: vktypes.DefaultSpeechSpec()}
		d := &stubProvider{id: "b", name: "B", text: "候选二", spec: vktypes.DefaultSpeechSpec()}
		var outcomes []string
		c := NewController(Config{
			Backend:   b,
			Capture:   audio.NewFakeCapture(),
			Providers: []vktypes.Provider{a, d},
			Settings: Settings{
				PickMode:                true,
				MultiProviderIDs:        []string{"a", "b"},
				ForcePasteWithoutTarget: true,
			},
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
			},
		})
		c.SetClock(time.Now, func(time.Duration) {
			b.mu.Lock()
			b.frontApp = platform.FrontApp{Name: "B", PID: 202, Handle: 202, FocusHandle: 2}
			b.mu.Unlock()
		})
		defer c.Shutdown()

		ctx := context.Background()
		if err := c.StartSession(ctx, false); err != nil {
			t.Fatal(err)
		}
		if err := c.StopRecording(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.ChooseCandidate(ctx, 0); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(b.pasted) != 1 || b.pasted[0] != "强制粘贴" || c.PendingTranscript() != "" || len(outcomes) != 1 || outcomes[0] != "committed" {
			t.Fatalf("ForcePasteWithoutTarget should paste directly: pasted=%v pending=%q outcomes=%v", b.pasted, c.PendingTranscript(), outcomes)
		}
	})

	t.Run("pickNormalSameTargetCommitsCleanly", func(t *testing.T) {
		b := &reviewBackend3852{}
		b.frontApp = platform.FrontApp{Name: "A", PID: 101, Handle: 101, FocusHandle: 1}
		a := &stubProvider{id: "a", name: "A", text: "同目标正常", spec: vktypes.DefaultSpeechSpec()}
		d := &stubProvider{id: "b", name: "B", text: "候选二", spec: vktypes.DefaultSpeechSpec()}
		var outcomes []string
		c := NewController(Config{
			Backend:   b,
			Capture:   audio.NewFakeCapture(),
			Providers: []vktypes.Provider{a, d},
			Settings: Settings{
				PickMode:                true,
				MultiProviderIDs:        []string{"a", "b"},
				ForcePasteWithoutTarget: false,
			},
			Callbacks: Callbacks{
				OnUtterance: func(o UtteranceOutcome) { outcomes = append(outcomes, o.Status) },
			},
		})
		c.SetClock(time.Now, func(time.Duration) {})
		defer c.Shutdown()

		ctx := context.Background()
		if err := c.StartSession(ctx, false); err != nil {
			t.Fatal(err)
		}
		if err := c.StopRecording(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.ChooseCandidate(ctx, 0); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if b.target != 101 || len(b.pasted) != 1 || b.pasted[0] != "同目标正常" || c.PendingTranscript() != "" || len(outcomes) != 1 || outcomes[0] != "committed" {
			t.Fatalf("normal same-target Pick commit failed: target=%d pasted=%v pending=%q outcomes=%v", b.target, b.pasted, c.PendingTranscript(), outcomes)
		}
	})
}
