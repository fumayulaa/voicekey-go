package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	qwenAppTokenURL    = "https://api.qianwen.com/dialog/asr/getToken"
	qwenAppPrefetchTTL = 60 * time.Second
)

type qwenAppToken struct {
	URL    string
	AppKey string
}

// QwenAppProvider implements Qwen App cloud ASR (cookie -> 60s cached token -> NLS WSS).
type QwenAppProvider struct {
	DataDir    string
	TokenURL   string
	HTTPClient *http.Client
	Accounts   *settings.AccountsStore

	mu         sync.Mutex
	cookie     string
	prefetched *qwenAppToken
	fetchedAt  time.Time
}

func NewQwenAppProvider(dataDir string) *QwenAppProvider {
	return &QwenAppProvider{
		DataDir:    dataDir,
		TokenURL:   qwenAppTokenURL,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
		Accounts:   settings.NewAccountsStore(dataDir),
	}
}

func (p *QwenAppProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "qwenapp",
		Name:    "千问 App",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:      vktypes.CodecPCM16,
			SampleRate: 16000,
			FrameMS:    20,
		},
		Auth: vktypes.AuthSpec{
			Type:            "cookie",
			LoginURL:        settings.QwenAppLogin.Page,
			CookieDomain:    settings.QwenAppLogin.Domain,
			RequiredCookies: []string{"tongyi_sso_ticket"},
			EnvOverride:     "VOICEKEY_QWENAPP",
		},
		Net: vktypes.NetSpec{AllowedHosts: []string{"api.qianwen.com", "*.qianwen.com", "*.aliyuncs.com"}},
	}
}

func (p *QwenAppProvider) Init(cfg map[string]any, auth string) error {
	if v := cfgString(cfg, "token_url"); v != "" {
		p.TokenURL = v
	}
	if strings.TrimSpace(auth) != "" {
		if picked, err := settings.QwenAppLogin.Pick(auth); err == nil {
			p.mu.Lock()
			p.cookie = picked
			p.mu.Unlock()
		}
	}
	return nil
}

func (p *QwenAppProvider) currentCookie() string {
	p.mu.Lock()
	c := p.cookie
	p.mu.Unlock()
	if c != "" {
		return c
	}
	if p.Accounts != nil {
		return p.Accounts.Get(settings.QwenAppLogin)
	}
	return ""
}

func (p *QwenAppProvider) fetchToken(ctx context.Context, cookie string) (qwenAppToken, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, bytes.NewReader([]byte(`{"source":"tongyi"}`)))
	if err != nil {
		return qwenAppToken{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	hc := p.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return qwenAppToken{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return qwenAppToken{}, err
	}
	var v struct {
		Success   bool   `json:"success"`
		ErrorCode string `json:"errorCode"`
		ErrorMsg  string `json:"errorMsg"`
		Data      struct {
			Domain    string `json:"domain"`
			AppKey    string `json:"appkey"`
			Token     string `json:"token"`
			Timestamp any    `json:"timestamp"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return qwenAppToken{}, err
	}
	if !v.Success {
		if v.ErrorCode == "NOT_LOGIN" {
			return qwenAppToken{}, fmt.Errorf("%w: qwenapp login expired", errAuthExpired)
		}
		msg := v.ErrorMsg
		if msg == "" {
			msg = v.ErrorCode
		}
		if msg == "" {
			msg = "unknown error"
		}
		return qwenAppToken{}, fmt.Errorf("qwenapp getToken failed: %s", msg)
	}
	if v.Data.Domain == "" || v.Data.AppKey == "" || v.Data.Token == "" {
		return qwenAppToken{}, errors.New("qwenapp getToken missing fields")
	}
	ts := fmt.Sprint(v.Data.Timestamp)
	wsURL := v.Data.Domain
	if !strings.HasPrefix(wsURL, "ws://") && !strings.HasPrefix(wsURL, "wss://") {
		wsURL = "wss://" + wsURL
	}
	return qwenAppToken{
		URL:    fmt.Sprintf("%s/ws/v1/recognition?token=%s&appkey=%s&timestamp=%s", wsURL, v.Data.Token, v.Data.AppKey, ts),
		AppKey: v.Data.AppKey,
	}, nil
}

func (p *QwenAppProvider) getToken(ctx context.Context, cookie string) (qwenAppToken, error) {
	p.mu.Lock()
	if p.prefetched != nil && p.cookie == cookie && time.Since(p.fetchedAt) < qwenAppPrefetchTTL {
		tok := *p.prefetched
		p.prefetched = nil
		p.mu.Unlock()
		return tok, nil
	}
	p.mu.Unlock()
	return p.fetchToken(ctx, cookie)
}

func (p *QwenAppProvider) Prewarm(ctx context.Context) error {
	cookie := p.currentCookie()
	if cookie == "" {
		return nil
	}
	p.mu.Lock()
	if p.prefetched != nil && p.cookie == cookie && time.Since(p.fetchedAt) < qwenAppPrefetchTTL {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	tok, err := p.fetchToken(ctx, cookie)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.cookie = cookie
	p.prefetched = &tok
	p.fetchedAt = time.Now()
	p.mu.Unlock()
	return nil
}

func (p *QwenAppProvider) VerifyAuth(ctx context.Context, auth string) error {
	cookie, err := settings.QwenAppLogin.Pick(auth)
	if err != nil {
		return err
	}
	_, err = p.fetchToken(ctx, cookie)
	return err
}

func (p *QwenAppProvider) Close() error { return nil }

func qwenAppHeader(event, sid, appKey string) map[string]any {
	return map[string]any{
		"reqid":     randUUIDSimple(),
		"sessionid": sid,
		"event":     event,
		"appKey":    appKey,
		"resid":     0,
	}
}

func (p *QwenAppProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	start := time.Now()
	cookie := p.currentCookie()
	if cookie == "" {
		err := fmt.Errorf("%w: qwenapp not logged in", errAuthExpired)
		emitEvent(onEvent, "qwenapp", sessionID, vktypes.EventAuthExpired, "", err.Error(), 0, false, start)
		return nil, err
	}
	tok, err := p.getToken(ctx, cookie)
	if err != nil {
		if errors.Is(err, errAuthExpired) {
			emitEvent(onEvent, "qwenapp", sessionID, vktypes.EventAuthExpired, "", err.Error(), 0, false, start)
		}
		return nil, err
	}
	conn, err := dialWS(ctx, tok.URL, nil, nil)
	if err != nil {
		return nil, err
	}
	sid := randUUIDSimple()
	startMsg, _ := json.Marshal(map[string]any{
		"header": qwenAppHeader("StartRecognition", sid, tok.AppKey),
		"payload": map[string]any{
			"format":                     "pcm",
			"sample_rate":                16000,
			"enable_intermediate_result": true,
		},
	})
	if err := conn.Write(ctx, websocket.MessageText, startMsg); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, data, err := conn.Read(waitCtx)
	cancel()
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, fmt.Errorf("qwenapp rejected start: %w", err)
	}
	var started struct {
		Header struct {
			Event         string `json:"event"`
			Message       string `json:"message"`
			StatusMessage string `json:"status_message"`
		} `json:"header"`
	}
	if err := json.Unmarshal(data, &started); err != nil || started.Header.Event != "RecognitionStarted" {
		_ = conn.Close(websocket.StatusInternalError, "")
		msg := started.Header.Message
		if msg == "" {
			msg = started.Header.StatusMessage
		}
		if msg == "" {
			msg = "识别失败"
		}
		return nil, fmt.Errorf("qwenapp %s", msg)
	}
	readCtx, readCancel := context.WithCancel(context.Background())
	s := &qwenAppSession{
		conn:       conn,
		sessionID:  sessionID,
		sid:        sid,
		appKey:     tok.AppKey,
		onEvent:    onEvent,
		start:      start,
		readCancel: readCancel,
		doneCh:     make(chan error, 1),
	}
	go s.readLoop(readCtx)
	return s, nil
}

type qwenAppSession struct {
	conn       *websocket.Conn
	sessionID  string
	sid        string
	appKey     string
	onEvent    func(vktypes.TranscriptEvent)
	start      time.Time
	readCancel context.CancelFunc
	doneCh     chan error

	mu     sync.Mutex
	text   string
	sent   int
	closed bool
}

func (s *qwenAppSession) readLoop(ctx context.Context) {
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.doneCh <- err
			return
		}
		var v struct {
			Header struct {
				Event         string `json:"event"`
				Message       string `json:"message"`
				StatusMessage string `json:"status_message"`
			} `json:"header"`
			Payload struct {
				Text          string `json:"text"`
				DebugInfoList []struct {
					Text string `json:"text"`
				} `json:"debug_info_list"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			continue
		}
		switch v.Header.Event {
		case "RecognitionResultChanged":
			t := v.Payload.Text
			if t != "" {
				s.mu.Lock()
				changed := t != s.text
				if changed {
					s.text = t
				}
				s.mu.Unlock()
				if changed {
					emitEvent(s.onEvent, "qwenapp", s.sessionID, vktypes.EventPartial, t, "", 0, false, s.start)
				}
			}
		case "RecognitionCompleted":
			t := v.Payload.Text
			if t == "" && len(v.Payload.DebugInfoList) > 0 {
				t = v.Payload.DebugInfoList[0].Text
			}
			if t != "" {
				s.mu.Lock()
				s.text = t
				s.mu.Unlock()
			}
			s.doneCh <- nil
			return
		case "TaskFailed", "RecognitionFailed":
			msg := v.Header.Message
			if msg == "" {
				msg = v.Header.StatusMessage
			}
			if msg == "" {
				msg = "识别失败"
			}
			s.doneCh <- fmt.Errorf("qwenapp %s", msg)
			return
		}
	}
}

func (s *qwenAppSession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	raw := pcmBytes(frame)
	s.sent += len(raw)
	s.mu.Unlock()
	if len(raw) == 0 {
		return nil
	}
	return s.conn.Write(ctx, websocket.MessageBinary, raw)
}

func (s *qwenAppSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	stopMsg, _ := json.Marshal(map[string]any{
		"header":  qwenAppHeader("StopRecognition", s.sid, s.appKey),
		"payload": map[string]any{},
	})
	_ = s.conn.Write(ctx, websocket.MessageText, stopMsg)

	var outcome error
	select {
	case outcome = <-s.doneCh:
	case <-time.After(30 * time.Second):
		outcome = errors.New("qwenapp timeout")
	case <-ctx.Done():
		outcome = ctx.Err()
	}
	s.readCancel()
	_ = s.conn.Close(websocket.StatusNormalClosure, "")

	s.mu.Lock()
	text := s.text
	sent := s.sent
	s.mu.Unlock()

	if outcome != nil && text == "" {
		emitEvent(s.onEvent, "qwenapp", s.sessionID, vktypes.EventError, "", outcome.Error(), 0, true, s.start)
		return outcome
	}
	if text == "" && sent == 0 {
		err := errors.New("no audio captured")
		emitEvent(s.onEvent, "qwenapp", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
		return err
	}
	emitEvent(s.onEvent, "qwenapp", s.sessionID, vktypes.EventFinal, text, "", 0, false, s.start)
	return nil
}

func (s *qwenAppSession) Cancel() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.readCancel()
	return s.conn.Close(websocket.StatusNormalClosure, "cancel")
}
