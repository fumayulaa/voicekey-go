package vkplugin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
)

// OpenAIASRConfig configures an OpenAI-compatible /audio/transcriptions provider
// (e.g., self-hosted Magpie ASR relay, StepFun, Groq Whisper, Gemini transcribe).
type OpenAIASRConfig struct {
	ID         string       `json:"id,omitempty"`
	Name       string       `json:"name,omitempty"`
	BaseURL    string       `json:"baseUrl"`
	APIKey     string       `json:"apiKey,omitempty"`
	Model      string       `json:"model"`
	Language   string       `json:"language,omitempty"`
	Prompt     string       `json:"prompt,omitempty"`
	TimeoutMS  int          `json:"timeoutMs,omitempty"`
	HTTPClient *http.Client `json:"-"`
}

// OpenAIHTTPProvider implements vktypes.Provider over standard OpenAI multipart
// /audio/transcriptions HTTP endpoints so BYOK/Magpie endpoints compose natively
// alongside VoiceKey's built-in streaming providers inside Parallel/Failover trees.
type OpenAIHTTPProvider struct {
	mu  sync.RWMutex
	cfg OpenAIASRConfig
}

func NewOpenAIHTTPProvider(cfg OpenAIASRConfig) *OpenAIHTTPProvider {
	if cfg.ID == "" {
		cfg.ID = "openai_http"
	}
	if cfg.Name == "" {
		cfg.Name = "OpenAI-Compatible ASR"
	}
	if cfg.TimeoutMS <= 0 {
		cfg.TimeoutMS = 12000
	}
	return &OpenAIHTTPProvider{cfg: cfg}
}

func (p *OpenAIHTTPProvider) Manifest() PluginManifest {
	p.mu.RLock()
	id, name := p.cfg.ID, p.cfg.Name
	p.mu.RUnlock()
	return PluginManifest{
		ID:      id,
		Name:    name,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "asr",
		Builtin: true,
		Enabled: true,
		Audio:   DefaultSpeechSpec(),
		Auth:    AuthSpec{Type: "api_key"},
	}
}

func (p *OpenAIHTTPProvider) Init(cfg map[string]any, auth string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v, ok := cfg["baseUrl"].(string); ok && strings.TrimSpace(v) != "" {
		p.cfg.BaseURL = strings.TrimSpace(v)
	}
	if v, ok := cfg["model"].(string); ok && strings.TrimSpace(v) != "" {
		p.cfg.Model = strings.TrimSpace(v)
	}
	if v, ok := cfg["language"].(string); ok {
		p.cfg.Language = strings.TrimSpace(v)
	}
	if v, ok := cfg["prompt"].(string); ok {
		p.cfg.Prompt = strings.TrimSpace(v)
	}
	if v, ok := cfg["apiKey"].(string); ok && strings.TrimSpace(v) != "" {
		p.cfg.APIKey = strings.TrimSpace(v)
	}
	if strings.TrimSpace(auth) != "" {
		p.cfg.APIKey = strings.TrimSpace(auth)
	}
	return nil
}

func (p *OpenAIHTTPProvider) Prewarm(_ context.Context) error { return nil }

func (p *OpenAIHTTPProvider) VerifyAuth(_ context.Context, auth string) error {
	p.mu.RLock()
	baseURL := p.cfg.BaseURL
	key := p.cfg.APIKey
	p.mu.RUnlock()
	if strings.TrimSpace(baseURL) == "" {
		return errors.New("vkplugin: openai_http baseUrl is empty")
	}
	if strings.TrimSpace(auth) == "" && strings.TrimSpace(key) == "" {
		return errors.New("vkplugin: openai_http apiKey is empty")
	}
	return nil
}

func (p *OpenAIHTTPProvider) Close() error { return nil }

func (p *OpenAIHTTPProvider) StartSession(_ context.Context, sessionID string, onEvent func(TranscriptEvent)) (Session, error) {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, errors.New("vkplugin: openai_http baseUrl is empty")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("vkplugin: openai_http model is empty")
	}
	return &openaiHTTPSession{
		cfg:       cfg,
		sessionID: sessionID,
		onEvent:   onEvent,
	}, nil
}

type openaiHTTPSession struct {
	mu        sync.Mutex
	cfg       OpenAIASRConfig
	sessionID string
	onEvent   func(TranscriptEvent)
	pcm       []int16
	cancelled bool
	finished  bool
}

func (s *openaiHTTPSession) PushFrame(_ context.Context, frame EncodedFrame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelled || s.finished {
		return nil
	}
	if len(frame.PCM16) > 0 {
		s.pcm = append(s.pcm, frame.PCM16...)
	} else if len(frame.RawBytes) >= 2 {
		s.pcm = append(s.pcm, dsp.PCM16BytesToInt16(frame.RawBytes)...)
	}
	return nil
}

func (s *openaiHTTPSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.cancelled || s.finished {
		s.mu.Unlock()
		return nil
	}
	s.finished = true
	pcm := make([]int16, len(s.pcm))
	copy(pcm, s.pcm)
	s.mu.Unlock()

	if len(pcm) == 0 {
		if s.onEvent != nil {
			s.onEvent(TranscriptEvent{
				ProviderID: s.cfg.ID,
				SessionID:  s.sessionID,
				Type:       EventFinal,
				Text:       "",
			})
		}
		return nil
	}

	t0 := time.Now()
	wav := encodeWAV16kMono(pcm)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return err
	}
	if _, err := fw.Write(wav); err != nil {
		return err
	}
	_ = mw.WriteField("model", s.cfg.Model)
	if s.cfg.Language != "" {
		_ = mw.WriteField("language", s.cfg.Language)
	}
	if s.cfg.Prompt != "" {
		_ = mw.WriteField("prompt", s.cfg.Prompt)
	}
	if err := mw.Close(); err != nil {
		return err
	}

	endpoint := strings.TrimRight(strings.TrimSpace(s.cfg.BaseURL), "/")
	if !strings.HasSuffix(endpoint, "/audio/transcriptions") {
		endpoint += "/audio/transcriptions"
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.TimeoutMS)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if s.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.APIKey)
	}
	client := s.cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: time.Duration(s.cfg.TimeoutMS)*time.Millisecond + time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		s.emitError(err.Error(), true)
		return nil
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		s.emitError(err.Error(), true)
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.emitError(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes))), resp.StatusCode >= 500 || resp.StatusCode == 429)
		return nil
	}
	var parsed struct {
		Text string `json:"text"`
	}
	text := strings.TrimSpace(string(respBytes))
	if err := json.Unmarshal(respBytes, &parsed); err == nil {
		text = strings.TrimSpace(parsed.Text)
	}
	if s.onEvent != nil {
		s.onEvent(TranscriptEvent{
			ProviderID: s.cfg.ID,
			SessionID:  s.sessionID,
			Type:       EventFinal,
			Text:       text,
			LatencyMS:  time.Since(t0).Milliseconds(),
		})
	}
	return nil
}

func (s *openaiHTTPSession) emitError(msg string, retryable bool) {
	if s.onEvent != nil {
		s.onEvent(TranscriptEvent{
			ProviderID: s.cfg.ID,
			SessionID:  s.sessionID,
			Type:       EventError,
			Retryable:  retryable,
			Message:    msg,
		})
	}
}

func (s *openaiHTTPSession) Cancel() error {
	s.mu.Lock()
	s.cancelled = true
	s.mu.Unlock()
	return nil
}

func encodeWAV16kMono(pcm []int16) []byte {
	dataSize := len(pcm) * 2
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)     // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1)     // Mono
	binary.LittleEndian.PutUint32(buf[24:28], 16000) // SampleRate
	binary.LittleEndian.PutUint32(buf[28:32], 32000) // ByteRate
	binary.LittleEndian.PutUint16(buf[32:34], 2)     // BlockAlign
	binary.LittleEndian.PutUint16(buf[34:36], 16)    // BitsPerSample
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(buf[44+i*2:46+i*2], uint16(s))
	}
	return buf
}
