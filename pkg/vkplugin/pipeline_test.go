package vkplugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
)

type fakeProvider struct {
	id          string
	kind        string
	codec       vkplugin.AudioCodec
	startErr    error
	startDelay  time.Duration
	midErr      bool
	delay       time.Duration
	partialText string
	finalText   string

	mu       sync.Mutex
	frames   []vkplugin.EncodedFrame
	opusLens []int
}

func (p *fakeProvider) Manifest() vkplugin.PluginManifest {
	spec := vkplugin.DefaultSpeechSpec()
	if p.codec != "" {
		spec.Codec = p.codec
	}
	if spec.Codec == vkplugin.CodecOpus {
		spec.Bitrate = 24000
		spec.OpusApp = vkplugin.OpusAppVoIP
	}
	k := p.kind
	if k == "" {
		k = "cloud"
	}
	return vkplugin.PluginManifest{
		ID:      p.id,
		Name:    p.id,
		Version: "1.0.0",
		API:     "v1",
		Kind:    k,
		Audio:   spec,
	}
}

func (p *fakeProvider) Init(map[string]any, string) error        { return nil }
func (p *fakeProvider) Prewarm(context.Context) error            { return nil }
func (p *fakeProvider) VerifyAuth(context.Context, string) error { return nil }
func (p *fakeProvider) Close() error                             { return nil }
func (p *fakeProvider) StartSession(ctx context.Context, sid string, onEvent func(vkplugin.TranscriptEvent)) (vkplugin.Session, error) {
	if p.startDelay > 0 {
		select {
		case <-time.After(p.startDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.startErr != nil {
		return nil, p.startErr
	}
	return &fakeSession{p: p, sid: sid, onEvent: onEvent}, nil
}

type fakeSession struct {
	p       *fakeProvider
	sid     string
	onEvent func(vkplugin.TranscriptEvent)
	pushed  int
}

func (s *fakeSession) PushFrame(_ context.Context, fr vkplugin.EncodedFrame) error {
	s.p.mu.Lock()
	s.p.frames = append(s.p.frames, fr)
	if len(fr.RawBytes) > 0 {
		s.p.opusLens = append(s.p.opusLens, len(fr.RawBytes))
	}
	s.p.mu.Unlock()
	s.pushed++
	if s.pushed == 1 && s.p.partialText != "" && s.onEvent != nil {
		s.onEvent(vkplugin.TranscriptEvent{
			ProviderID: s.p.id,
			SessionID:  s.sid,
			Type:       vkplugin.EventPartial,
			Text:       s.p.partialText,
		})
	}
	return nil
}

func (s *fakeSession) Finish(_ context.Context) error {
	if s.p.delay > 0 {
		time.Sleep(s.p.delay)
	}
	if s.onEvent == nil {
		return nil
	}
	if s.p.midErr {
		s.onEvent(vkplugin.TranscriptEvent{
			ProviderID: s.p.id,
			SessionID:  s.sid,
			Type:       vkplugin.EventError,
			Retryable:  true,
			Message:    "simulated stream drop",
		})
		return nil
	}
	s.onEvent(vkplugin.TranscriptEvent{
		ProviderID: s.p.id,
		SessionID:  s.sid,
		Type:       vkplugin.EventFinal,
		Text:       s.p.finalText,
		LatencyMS:  s.p.delay.Milliseconds() + 5,
	})
	return nil
}

func (s *fakeSession) Cancel() error { return nil }

func synthSpeech(samples int) []int16 {
	out := make([]int16, samples)
	for i := range out {
		tm := float64(i) / float64(dsp.SampleRate)
		v := 0.35*math.Sin(2*math.Pi*190*tm) + 0.20*math.Sin(2*math.Pi*570*tm) + 0.12*math.Sin(2*math.Pi*1600*tm)
		out[i] = int16(v * 20000)
	}
	return out
}

func TestNestedPluginInPluginPipeline(t *testing.T) {
	// Nested graph:
	// Pipeline(
	//   Audio: Chain(LeadSilence(40ms) + VoicePrivacy(fixed))
	//   ASR:   Failover(
	//            start-error-node,
	//            Parallel(doubao[Opus/WASM], qwen[PCM16], selector=Primary)
	//          )
	//   Text:  Chain(Hotwords("分析牌"->"安卓版", "magpy"->"Magpie") + Punctuation(StripTrailing))
	// )
	bad := &fakeProvider{id: "broken", startErr: errors.New("dial timeout")}
	doubao := &fakeProvider{
		id:          "doubao",
		codec:       vkplugin.CodecOpus,
		delay:       25 * time.Millisecond,
		partialText: "测试分析牌",
		finalText:   "测试一下分析牌和magpy。",
	}
	qwen := &fakeProvider{
		id:          "qwen",
		codec:       vkplugin.CodecPCM16,
		delay:       5 * time.Millisecond,
		partialText: "测试安卓",
		finalText:   "测试一下安卓版和Magpie。",
	}

	par, err := vkplugin.NewParallelProvider(vkplugin.ParallelConfig{
		ID:           "parallel:dual",
		Children:     []vkplugin.Provider{doubao, qwen},
		Selector:     vkplugin.PrimarySelector{},
		PartialMode:  "fastest",
		GraceTimeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewParallelProvider: %v", err)
	}

	failover, err := vkplugin.NewFailoverProvider(vkplugin.FailoverConfig{
		ID:       "failover:main",
		Children: []vkplugin.Provider{bad, par},
	})
	if err != nil {
		t.Fatalf("NewFailoverProvider: %v", err)
	}

	hw, err := vkplugin.NewHotwordTextPlugin("hw", []vkplugin.HotwordRule{
		{From: "分析牌", To: "安卓版"},
		{From: "magpy", To: "Magpie", CaseInsensitive: true},
	})
	if err != nil {
		t.Fatalf("NewHotwordTextPlugin: %v", err)
	}

	pipe, err := vkplugin.NewPipelineProvider(vkplugin.PipelineConfig{
		ID:    "pipeline:root",
		Child: failover,
		AudioPlugins: []vkplugin.AudioPlugin{
			&vkplugin.ChainAudioPlugin{
				Plugins: []vkplugin.AudioPlugin{
					&vkplugin.LeadSilenceAudioPlugin{Millis: 40},
					&vkplugin.VoicePrivacyAudioPlugin{Fixed: true, Semitones: -2.0, Alpha: 1.14},
				},
			},
		},
		TextPlugins: []vkplugin.TextPlugin{
			&vkplugin.ChainTextPlugin{
				Plugins: []vkplugin.TextPlugin{
					hw,
					&vkplugin.PunctuationTextPlugin{StripTrailing: true, SpaceCJKASCII: true},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewPipelineProvider: %v", err)
	}

	var mu sync.Mutex
	var events []vkplugin.TranscriptEvent
	var finalCands []vkplugin.CandidateResult

	ctx := vkplugin.WithCandidateObserver(context.Background(), func(_ string, final bool, cands []vkplugin.CandidateResult) {
		if final {
			mu.Lock()
			finalCands = cands
			mu.Unlock()
		}
	})

	sess, err := pipe.StartSession(ctx, "sess-1", func(ev vkplugin.TranscriptEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	// Push an Android-sized 200ms chunk (3200 samples) as raw little-endian bytes.
	pcm := synthSpeech(3200)
	if err := sess.PushFrame(ctx, vkplugin.EncodedFrame{RawBytes: dsp.Int16ToPCM16Bytes(pcm)}); err != nil {
		t.Fatalf("PushFrame: %v", err)
	}
	if err := sess.Finish(ctx); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	// Verify real libopus.wasm Opus frames were produced for doubao (40ms lead + 200ms = 12 frames).
	doubao.mu.Lock()
	opusCount := len(doubao.opusLens)
	doubao.mu.Unlock()
	if opusCount < 11 {
		t.Fatalf("expected >=11 real WASM Opus frames for doubao, got %d", opusCount)
	}

	// Verify final text went through hotword + CJK-ASCII spacing + strip trailing punctuation.
	mu.Lock()
	defer mu.Unlock()
	var finalEv *vkplugin.TranscriptEvent
	for i := range events {
		if events[i].Type == vkplugin.EventFinal {
			finalEv = &events[i]
		}
	}
	if finalEv == nil {
		t.Fatalf("missing EventFinal, got events=%+v", events)
	}
	want := "测试一下安卓版和 Magpie"
	if finalEv.Text != want {
		t.Fatalf("final text = %q, want %q", finalEv.Text, want)
	}
	if len(finalCands) != 2 {
		t.Fatalf("expected 2 parallel candidates, got %d", len(finalCands))
	}
	if !finalCands[0].Selected || finalCands[0].ProviderID != "doubao" {
		t.Fatalf("expected doubao selected, got %+v", finalCands)
	}
}

func TestOfflineSkipsVoicePrivacy(t *testing.T) {
	off := &fakeProvider{id: "local_off", kind: "offline", codec: vkplugin.CodecPCM16, finalText: "离线原文"}
	pipe, err := vkplugin.NewPipelineProvider(vkplugin.PipelineConfig{
		Child: off,
		AudioPlugins: []vkplugin.AudioPlugin{
			&vkplugin.VoicePrivacyAudioPlugin{Fixed: true, Semitones: 2.5, Alpha: 0.82},
		},
	})
	if err != nil {
		t.Fatalf("NewPipelineProvider: %v", err)
	}

	raw := synthSpeech(640)
	ctx := context.Background()
	sess, err := pipe.StartSession(ctx, "off-1", func(vkplugin.TranscriptEvent) {})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := sess.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: raw}); err != nil {
		t.Fatalf("PushFrame: %v", err)
	}
	_ = sess.Finish(ctx)

	off.mu.Lock()
	defer off.mu.Unlock()
	if len(off.frames) != 2 {
		t.Fatalf("expected 2 frames (640/320), got %d", len(off.frames))
	}
	for i := 0; i < 320; i++ {
		if off.frames[0].PCM16[i] != raw[i] {
			t.Fatalf("offline PCM mutated at sample %d: got %d want %d", i, off.frames[0].PCM16[i], raw[i])
		}
	}
}

func TestMidStreamFailoverReplaysAudio(t *testing.T) {
	flaky := &fakeProvider{id: "flaky", midErr: true}
	backup := &fakeProvider{id: "backup", finalText: "灾备通道成功"}

	fo, err := vkplugin.NewFailoverProvider(vkplugin.FailoverConfig{
		Children: []vkplugin.Provider{flaky, backup},
	})
	if err != nil {
		t.Fatalf("NewFailoverProvider: %v", err)
	}

	var got vkplugin.TranscriptEvent
	ctx := context.Background()
	sess, err := fo.StartSession(ctx, "fo-1", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal {
			got = ev
		}
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := sess.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: synthSpeech(960)}); err != nil {
		t.Fatalf("PushFrame: %v", err)
	}
	if err := sess.Finish(ctx); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	if got.ProviderID != "backup" || got.Text != "灾备通道成功" {
		t.Fatalf("unexpected failover result: %+v", got)
	}
	backup.mu.Lock()
	nFrames := len(backup.frames)
	backup.mu.Unlock()
	if nFrames != 3 {
		t.Fatalf("expected 3 replayed frames on backup, got %d", nFrames)
	}
}

func TestOpenAIHTTPProviderAndPolishFallback(t *testing.T) {
	// 1. Mock OpenAI /audio/transcriptions
	var gotModel, gotAuth string
	var gotWAVHeader string
	asrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		gotModel = r.FormValue("model")
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		defer f.Close()
		b, _ := io.ReadAll(f)
		if len(b) >= 12 {
			gotWAVHeader = string(b[0:4]) + ":" + string(b[8:12])
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"text": "嗯那个今天测试Magpie转写"})
	}))
	defer asrSrv.Close()

	// 2. Mock OpenAI /chat/completions that returns 500 to verify safe fallback
	badPolishSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream overloaded", 500)
	}))
	defer badPolishSrv.Close()

	// 3. Mock OpenAI /chat/completions that succeeds
	goodPolishSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "今天测试 Magpie 转写。"}},
			},
		})
	}))
	defer goodPolishSrv.Close()

	asr := vkplugin.NewOpenAIHTTPProvider(vkplugin.OpenAIASRConfig{
		ID:      "magpie_asr",
		BaseURL: asrSrv.URL,
		APIKey:  "sk-test-token",
		Model:   "gemini-transcribe-1",
	})

	// Test fallback on error
	pipeFallback, _ := vkplugin.NewPipelineProvider(vkplugin.PipelineConfig{
		Child: asr,
		TextPlugins: []vkplugin.TextPlugin{
			vkplugin.NewOpenAIPolishTextPlugin(vkplugin.OpenAIPolishConfig{
				BaseURL:       badPolishSrv.URL,
				Model:         "flash",
				FallbackToRaw: true,
			}),
		},
	})

	var fallbackOut string
	ctx := context.Background()
	s1, err := pipeFallback.StartSession(ctx, "oa-1", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal {
			fallbackOut = ev.Text
		}
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	_ = s1.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: synthSpeech(640)})
	_ = s1.Finish(ctx)

	if gotAuth != "Bearer sk-test-token" || gotModel != "gemini-transcribe-1" || gotWAVHeader != "RIFF:WAVE" {
		t.Fatalf("unexpected OpenAI ASR request: auth=%q model=%q wav=%q", gotAuth, gotModel, gotWAVHeader)
	}
	if fallbackOut != "嗯那个今天测试Magpie转写" {
		t.Fatalf("expected raw fallback text, got %q", fallbackOut)
	}

	// Test successful polish
	pipeGood, _ := vkplugin.NewPipelineProvider(vkplugin.PipelineConfig{
		Child: asr,
		TextPlugins: []vkplugin.TextPlugin{
			vkplugin.NewOpenAIPolishTextPlugin(vkplugin.OpenAIPolishConfig{
				BaseURL:       goodPolishSrv.URL,
				Model:         "flash",
				FallbackToRaw: true,
			}),
		},
	})
	var goodOut string
	s2, _ := pipeGood.StartSession(ctx, "oa-2", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal {
			goodOut = ev.Text
		}
	})
	_ = s2.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: synthSpeech(640)})
	_ = s2.Finish(ctx)
	if !strings.Contains(goodOut, "Magpie") || strings.Contains(goodOut, "嗯那个") {
		t.Fatalf("expected polished text, got %q", goodOut)
	}
}

func TestParallelAsyncStartZeroBlockPrebuffer(t *testing.T) {
	slowA := &fakeProvider{
		id:         "slow_doubao",
		codec:      vkplugin.CodecOpus,
		startDelay: 220 * time.Millisecond,
		finalText:  "异步握手零吞字。",
	}
	slowB := &fakeProvider{
		id:         "slow_qwen",
		codec:      vkplugin.CodecPCM16,
		startDelay: 180 * time.Millisecond,
		finalText:  "异步握手零吞字",
	}

	par, err := vkplugin.NewParallelProvider(vkplugin.ParallelConfig{
		ID:           "parallel:async",
		Children:     []vkplugin.Provider{slowA, slowB},
		Selector:     vkplugin.PrimarySelector{},
		GraceTimeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewParallelProvider: %v", err)
	}

	var mu sync.Mutex
	var gotFinal string
	t0 := time.Now()
	sess, err := par.StartSession(context.Background(), "async-1", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal {
			mu.Lock()
			gotFinal = ev.Text
			mu.Unlock()
		}
	})
	startElapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if startElapsed > 80*time.Millisecond {
		t.Fatalf("StartSession blocked for %v; expected <80ms non-blocking return", startElapsed)
	}

	// Push 5 chunks immediately BEFORE either child finishes dialing.
	for i := 0; i < 5; i++ {
		if err := sess.PushFrame(context.Background(), vkplugin.EncodedFrame{PCM16: synthSpeech(640)}); err != nil {
			t.Fatalf("PushFrame[%d]: %v", i, err)
		}
	}
	if err := sess.Finish(context.Background()); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	slowB.mu.Lock()
	bFrames := len(slowB.frames)
	slowB.mu.Unlock()
	if bFrames < 10 {
		t.Fatalf("expected all pre-buffered frames (>=10) delivered to slow_qwen, got %d", bFrames)
	}
	slowA.mu.Lock()
	aOpus := len(slowA.opusLens)
	slowA.mu.Unlock()
	if aOpus < 9 {
		t.Fatalf("expected pre-buffered Opus frames (>=9) delivered to slow_doubao, got %d", aOpus)
	}
	mu.Lock()
	finalText := gotFinal
	mu.Unlock()
	if finalText != "异步握手零吞字。" {
		t.Fatalf("got final %q, want %q", finalText, "异步握手零吞字。")
	}
}

func TestParallelCancelDuringAsyncDial(t *testing.T) {
	verySlow := &fakeProvider{
		id:         "very_slow",
		startDelay: 2 * time.Second,
		finalText:  "should not emit",
	}
	par, err := vkplugin.NewParallelProvider(vkplugin.ParallelConfig{
		ID:       "parallel:cancel",
		Children: []vkplugin.Provider{verySlow},
	})
	if err != nil {
		t.Fatalf("NewParallelProvider: %v", err)
	}
	sess, err := par.StartSession(context.Background(), "cancel-1", func(ev vkplugin.TranscriptEvent) {
		t.Errorf("unexpected event after cancel: %+v", ev)
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	_ = sess.PushFrame(context.Background(), vkplugin.EncodedFrame{PCM16: synthSpeech(320)})
	t0 := time.Now()
	if err := sess.Cancel(); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Fatalf("Cancel took %v; expected immediate abort of async dial", d)
	}
}

func TestSilenceDoesNotTriggerFailoverCooldown(t *testing.T) {
	doubao := &fakeProvider{id: "doubao", codec: vkplugin.CodecPCM16, finalText: ""}
	qwen := &fakeProvider{id: "qwen", codec: vkplugin.CodecPCM16, finalText: ""}
	backup := &fakeProvider{id: "wetype", codec: vkplugin.CodecPCM16, finalText: "不应降级到备路"}

	par, err := vkplugin.NewParallelProvider(vkplugin.ParallelConfig{
		ID:       "parallel:dual",
		Children: []vkplugin.Provider{doubao, qwen},
		Selector: vkplugin.PrimarySelector{},
	})
	if err != nil {
		t.Fatalf("NewParallelProvider: %v", err)
	}
	fo, err := vkplugin.NewFailoverProvider(vkplugin.FailoverConfig{
		ID:       "failover:main",
		Children: []vkplugin.Provider{par, backup},
		Cooldown: 20 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewFailoverProvider: %v", err)
	}

	// Utterance 1: pure silence -> both primary channels cleanly return empty text.
	var ev1 vkplugin.TranscriptEvent
	s1, err := fo.StartSession(context.Background(), "sil-1", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal || ev.Type == vkplugin.EventError {
			ev1 = ev
		}
	})
	if err != nil {
		t.Fatalf("StartSession(1): %v", err)
	}
	_ = s1.PushFrame(context.Background(), vkplugin.EncodedFrame{PCM16: make([]int16, 640)})
	_ = s1.Finish(context.Background())
	if ev1.Type != vkplugin.EventFinal || ev1.Text != "" {
		t.Fatalf("expected clean EventFinal empty on silence, got %+v", ev1)
	}

	// Utterance 2 immediately after (inside 20s window): must still hit primary doubao, NOT backup wetype!
	doubao.finalText = "主力双路未冷却。"
	qwen.finalText = "主力双路未冷却"
	var ev2 vkplugin.TranscriptEvent
	s2, err := fo.StartSession(context.Background(), "sil-2", func(ev vkplugin.TranscriptEvent) {
		if ev.Type == vkplugin.EventFinal || ev.Type == vkplugin.EventError {
			ev2 = ev
		}
	})
	if err != nil {
		t.Fatalf("StartSession(2): %v", err)
	}
	_ = s2.PushFrame(context.Background(), vkplugin.EncodedFrame{PCM16: synthSpeech(640)})
	_ = s2.Finish(context.Background())
	if ev2.Type != vkplugin.EventFinal || ev2.ProviderID != "doubao" || ev2.Text != "主力双路未冷却。" {
		t.Fatalf("expected immediate follow-up utterance to stay on primary doubao, got %+v", ev2)
	}
}
