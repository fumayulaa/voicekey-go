package providers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	iflyHost      = "100ime-iat-api.xfyun.cn"
	iflyPath      = "/v2/iat"
	iflyAppID     = "100IME"
	iflyAPIKey    = "15461402826c8360ebcf1270cbba88e5"
	iflyAPISecret = "sH8v2wSSxxHTy1UNfN6dFaSqVjlmR7BB"
	iflyChunkSize = 1280 // 40ms @ 16kHz 16-bit mono
)

func iflyAuthURL(scheme, host, path string, now time.Time) string {
	date := now.UTC().Format(http.TimeFormat)
	origin := fmt.Sprintf("host: %s\ndate: %s\nGET %s HTTP/1.1", host, date, path)
	mac := hmac.New(sha256.New, []byte(iflyAPISecret))
	mac.Write([]byte(origin))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	authOrigin := fmt.Sprintf(`api_key="%s", algorithm="hmac-sha256", headers="host date request-line", signature="%s"`, iflyAPIKey, sig)
	auth := base64.StdEncoding.EncodeToString([]byte(authOrigin))
	return fmt.Sprintf("%s://%s%s?authorization=%s&date=%s&host=%s", scheme, host, path, queryEncodeRFC3986(auth), queryEncodeRFC3986(date), host)
}

type iflyPGSTracker struct {
	segs map[int64]string
}

func newIflyPGSTracker() *iflyPGSTracker {
	return &iflyPGSTracker{segs: map[int64]string{}}
}

func (p *iflyPGSTracker) apply(raw []byte) (text string, isLast bool, err error) {
	var v struct {
		Code    int64  `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Status int64 `json:"status"`
			Result *struct {
				SN  int64   `json:"sn"`
				PGS string  `json:"pgs"`
				RG  []int64 `json:"rg"`
				WS  []struct {
					CW []struct {
						W string `json:"w"`
					} `json:"cw"`
				} `json:"ws"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", false, err
	}
	if v.Code != 0 {
		msg := v.Message
		if msg == "" {
			msg = "识别失败"
		}
		return "", false, fmt.Errorf("iflytek %s (%d)", msg, v.Code)
	}
	if r := v.Data.Result; r != nil {
		var sb strings.Builder
		for _, w := range r.WS {
			if len(w.CW) > 0 {
				sb.WriteString(w.CW[0].W)
			}
		}
		if r.PGS == "rpl" && len(r.RG) == 2 {
			a, b := r.RG[0], r.RG[1]
			for k := range p.segs {
				if k >= a && k <= b {
					delete(p.segs, k)
				}
			}
		}
		p.segs[r.SN] = sb.String()
	}
	keys := make([]int64, 0, len(p.segs))
	for k := range p.segs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	var out strings.Builder
	for _, k := range keys {
		out.WriteString(p.segs[k])
	}
	return out.String(), v.Data.Status == 2, nil
}

func iflyFrameJSON(status int, audio []byte, first bool) []byte {
	b64 := base64.StdEncoding.EncodeToString(audio)
	data := map[string]any{
		"status":   status,
		"format":   "audio/L16;rate=16000",
		"encoding": "raw",
		"audio":    b64,
	}
	var payload map[string]any
	if first {
		payload = map[string]any{
			"common": map[string]any{"app_id": iflyAppID},
			"business": map[string]any{
				"language": "zh_cn",
				"domain":   "iat",
				"accent":   "mandarin",
				"eos":      3000,
				"dwa":      "wpgs",
				"nunum":    1,
				"ptt":      1,
			},
			"data": data,
		}
	} else {
		payload = map[string]any{"data": data}
	}
	b, _ := json.Marshal(payload)
	return b
}

// IflytekProvider implements iFlytek IAT WebSocket ASR with HMAC-SHA256 auth and wpgs rpl replacement.
type IflytekProvider struct {
	WSURLOverride string
}

func NewIflytekProvider() *IflytekProvider {
	return &IflytekProvider{}
}

func (p *IflytekProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "iflytek",
		Name:    "讯飞输入法",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:      vktypes.CodecPCM16,
			SampleRate: 16000,
			FrameMS:       20,
			LeadSilenceMS: 200,
		},
		Auth: vktypes.AuthSpec{Type: "none"},
		Net:  vktypes.NetSpec{AllowedHosts: []string{iflyHost}},
	}
}

func (p *IflytekProvider) Init(cfg map[string]any, _ string) error {
	if v := cfgString(cfg, "ws_url"); v != "" {
		p.WSURLOverride = v
	}
	return nil
}

func (p *IflytekProvider) Prewarm(ctx context.Context) error {
	target := p.WSURLOverride
	if target == "" {
		target = "wss://" + iflyHost + iflyPath
	}
	return warmOrigin(ctx, target)
}
func (p *IflytekProvider) VerifyAuth(_ context.Context, _ string) error { return nil }
func (p *IflytekProvider) Close() error                             { return nil }

func (p *IflytekProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	u := p.WSURLOverride
	if u == "" {
		u = iflyAuthURL("wss", iflyHost, iflyPath, time.Now())
	}
	conn, err := dialWS(ctx, u, nil, nil)
	if err != nil {
		return nil, err
	}
	readCtx, readCancel := context.WithCancel(context.Background())
	s := &iflySession{
		conn:       conn,
		sessionID:  sessionID,
		onEvent:    onEvent,
		start:      time.Now(),
		first:      true,
		pgs:        newIflyPGSTracker(),
		readCancel: readCancel,
		doneCh:     make(chan error, 1),
	}
	go s.readLoop(readCtx)
	return s, nil
}

type iflySession struct {
	conn       *websocket.Conn
	sessionID  string
	onEvent    func(vktypes.TranscriptEvent)
	start      time.Time
	readCancel context.CancelFunc
	doneCh     chan error

	mu     sync.Mutex
	buf    []byte
	first  bool
	pgs    *iflyPGSTracker
	text   string
	closed bool
}

func (s *iflySession) readLoop(ctx context.Context) {
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.doneCh <- err
			return
		}
		s.mu.Lock()
		text, isLast, perr := s.pgs.apply(data)
		changed := perr == nil && text != s.text
		if changed {
			s.text = text
		}
		s.mu.Unlock()
		if perr != nil {
			s.doneCh <- perr
			return
		}
		if changed {
			emitEvent(s.onEvent, "iflytek", s.sessionID, vktypes.EventPartial, text, "", 0, false, s.start)
		}
		if isLast {
			s.doneCh <- nil
			return
		}
	}
}

func (s *iflySession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.buf = append(s.buf, pcmBytes(frame)...)
	var sends [][]byte
	for len(s.buf) >= iflyChunkSize {
		chunk := make([]byte, iflyChunkSize)
		copy(chunk, s.buf[:iflyChunkSize])
		s.buf = s.buf[iflyChunkSize:]
		status := 1
		if s.first {
			status = 0
		}
		sends = append(sends, iflyFrameJSON(status, chunk, s.first))
		s.first = false
	}
	s.mu.Unlock()

	for _, msg := range sends {
		if err := s.conn.Write(ctx, websocket.MessageText, msg); err != nil {
			return err
		}
	}
	return nil
}

func (s *iflySession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	rem := s.buf
	s.buf = nil
	first := s.first
	s.mu.Unlock()

	if len(rem) > 0 {
		status := 1
		if first {
			status = 0
		}
		if err := s.conn.Write(ctx, websocket.MessageText, iflyFrameJSON(status, rem, first)); err != nil {
			s.readCancel()
			_ = s.conn.Close(websocket.StatusNormalClosure, "")
			return err
		}
		first = false
	}
	_ = s.conn.Write(ctx, websocket.MessageText, iflyFrameJSON(2, nil, first))

	var outcome error
	select {
	case outcome = <-s.doneCh:
	case <-time.After(2500 * time.Millisecond):
	case <-ctx.Done():
		outcome = ctx.Err()
	}
	s.readCancel()
	_ = s.conn.Close(websocket.StatusNormalClosure, "")

	s.mu.Lock()
	text := s.text
	s.mu.Unlock()
	if outcome != nil && text == "" {
		emitEvent(s.onEvent, "iflytek", s.sessionID, vktypes.EventError, "", outcome.Error(), 0, true, s.start)
		return outcome
	}
	if text == "" {
		err := errors.New("iflytek returned empty transcript")
		emitEvent(s.onEvent, "iflytek", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
		return err
	}
	emitEvent(s.onEvent, "iflytek", s.sessionID, vktypes.EventFinal, text, "", 0, false, s.start)
	return nil
}

func (s *iflySession) Cancel() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.buf = nil
	s.mu.Unlock()
	s.readCancel()
	return s.conn.Close(websocket.StatusNormalClosure, "cancel")
}
