package providers

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	bageshuoBase      = "https://dict-typeless.youdao.com"
	bageshuoVersion   = "1.0.30"
	bageshuoUA        = "bageshuo/1.0.30"
	bageshuoKeyID     = "typeless_mac_main"
	bageshuoSecret    = "1TNWxQEtUtTg1XkhvJvQJl84TmtLXmCe"
	bageshuoModel     = "Mac14,2"
	bageshuoCacheFile = "bageshuo.json"
)

type bageshuoDev struct {
	Device string `json:"device"`
}

func loadBageshuoDevice(dataDir string) string {
	var d bageshuoDev
	if err := settings.LoadCache(dataDir, bageshuoCacheFile, &d); err == nil && d.Device != "" {
		return d.Device
	}
	d.Device = randUUID()
	_ = settings.SaveCache(dataDir, bageshuoCacheFile, d)
	return d.Device
}

func bageshuoABTest(device string) uint32 {
	var h uint32
	for i := 0; i < len(device); i++ {
		h = h*31 + uint32(device[i])
	}
	return h % 10
}

func bageshuoSignedQuery(device string, now int64) url.Values {
	pairs := [][2]string{
		{"product", "typeless"},
		{"appVersion", bageshuoVersion},
		{"client", "mac"},
		{"mid", device},
		{"vendor", "direct"},
		{"screen", "1920x1080"},
		{"model", bageshuoModel},
		{"imei", device},
		{"network", "wifi"},
		{"keyfrom", "typeless." + bageshuoVersion + ".mac"},
		{"abtest", strconv.FormatUint(uint64(bageshuoABTest(device)), 10)},
		{"yduuid", device},
		{"keyid", bageshuoKeyID},
		{"mysticTime", strconv.FormatInt(now, 10)},
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
	plainParts := make([]string, len(pairs))
	pointParts := make([]string, len(pairs))
	q := url.Values{}
	for i, kv := range pairs {
		plainParts[i] = kv[0] + "=" + kv[1]
		pointParts[i] = kv[0]
		q.Set(kv[0], kv[1])
	}
	sum := md5.Sum([]byte(strings.Join(plainParts, "&") + "&key=" + bageshuoSecret))
	q.Set("sign", hex.EncodeToString(sum[:]))
	q.Set("pointParam", strings.Join(pointParts, ","))
	q.Set("generationStreaming", "true")
	q.Set("osName", "macOS")
	q.Set("osVersion", "14.0")
	q.Set("architecture", "arm64")
	q.Set("chip", "")
	q.Set("deviceModel", bageshuoModel)
	return q
}

func bageshuoOfficialURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "wss" && (host == "youdao.com" || strings.HasSuffix(host, ".youdao.com")) {
		return u.String(), true
	}
	return "", false
}

// BageshuoProvider implements Youdao Bageshuo cookie-auth MD5-ticket WSS ASR.
type BageshuoProvider struct {
	DataDir          string
	BaseURL          string
	AllowInsecureURL bool // test-only hook for httptest loopback WS servers
	HTTPClient       *http.Client
	Accounts         *settings.AccountsStore

	mu     sync.Mutex
	cookie string
}

func NewBageshuoProvider(dataDir string) *BageshuoProvider {
	return &BageshuoProvider{
		DataDir:    dataDir,
		BaseURL:    bageshuoBase,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
		Accounts:   settings.NewAccountsStore(dataDir),
	}
}

func (p *BageshuoProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "bageshuo",
		Name:    "叭哥说",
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
			LoginURL:        settings.BageshuoLogin.Page,
			CookieDomain:    settings.BageshuoLogin.Domain,
			RequiredCookies: []string{"DICT_PERS", "DICT_SESS", "DICT_LOGIN"},
			EnvOverride:     "VOICEKEY_BAGESHUO",
		},
		Net: vktypes.NetSpec{AllowedHosts: []string{"dict-typeless.youdao.com", "*.youdao.com"}},
	}
}

func (p *BageshuoProvider) Init(cfg map[string]any, auth string) error {
	if v := cfgString(cfg, "base_url"); v != "" {
		p.BaseURL = strings.TrimRight(v, "/")
	}
	if strings.TrimSpace(auth) != "" {
		if picked, err := settings.BageshuoLogin.Pick(auth); err == nil {
			p.mu.Lock()
			p.cookie = picked
			p.mu.Unlock()
		}
	}
	return nil
}

func (p *BageshuoProvider) Prewarm(_ context.Context) error { return nil }
func (p *BageshuoProvider) Close() error                    { return nil }

func (p *BageshuoProvider) currentCookie() string {
	p.mu.Lock()
	c := p.cookie
	p.mu.Unlock()
	if c != "" {
		return c
	}
	if p.Accounts != nil {
		return p.Accounts.Get(settings.BageshuoLogin)
	}
	return ""
}

func (p *BageshuoProvider) fetchTicket(ctx context.Context, cookie string) (string, error) {
	q := bageshuoSignedQuery(loadBageshuoDevice(p.DataDir), nowMS())
	reqURL := p.BaseURL + "/api/v1/realtime/tickets?" + q.Encode()
	body := []byte(`{"protocolVersion":1,"capabilities":{"generationStreaming":true}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", bageshuoUA)
	hc := p.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusUnauthorized {
		return "", fmt.Errorf("%w: bageshuo login expired", errAuthExpired)
	}
	var v struct {
		Message string `json:"message"`
		Msg     string `json:"msg"`
		WSURL   string `json:"websocketUrl"`
		Data    *struct {
			WSURL string `json:"websocketUrl"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &v)
	wsURL := v.WSURL
	if v.Data != nil && v.Data.WSURL != "" {
		wsURL = v.Data.WSURL
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && wsURL != "" {
		if p.AllowInsecureURL {
			return wsURL, nil
		}
		if official, ok := bageshuoOfficialURL(wsURL); ok {
			return official, nil
		}
		return "", errors.New("bageshuo returned non-youdao websocket host")
	}
	msg := v.Message
	if msg == "" {
		msg = v.Msg
	}
	if msg == "" {
		msg = "unknown error"
	}
	return "", fmt.Errorf("bageshuo ticket failed: %s (%d)", msg, resp.StatusCode)
}

func (p *BageshuoProvider) VerifyAuth(ctx context.Context, auth string) error {
	cookie, err := settings.BageshuoLogin.Pick(auth)
	if err != nil {
		return err
	}
	_, err = p.fetchTicket(ctx, cookie)
	return err
}

func bageshuoWaitFor(ctx context.Context, conn *websocket.Conn, wantType string) error {
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		_, data, err := conn.Read(waitCtx)
		if err != nil {
			return err
		}
		var v struct {
			Type    string `json:"type"`
			Payload struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"payload"`
		}
		if json.Unmarshal(data, &v) != nil {
			continue
		}
		if v.Type == wantType {
			return nil
		}
		if v.Type == "error" {
			return fmt.Errorf("bageshuo %s (%s)", v.Payload.Message, v.Payload.Code)
		}
	}
}

func (p *BageshuoProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	start := time.Now()
	cookie := p.currentCookie()
	if cookie == "" {
		err := fmt.Errorf("%w: bageshuo not logged in", errAuthExpired)
		emitEvent(onEvent, "bageshuo", sessionID, vktypes.EventAuthExpired, "", err.Error(), 0, false, start)
		return nil, err
	}
	wsURL, err := p.fetchTicket(ctx, cookie)
	if err != nil {
		if errors.Is(err, errAuthExpired) {
			emitEvent(onEvent, "bageshuo", sessionID, vktypes.EventAuthExpired, "", err.Error(), 0, false, start)
		}
		return nil, err
	}
	hdr := http.Header{}
	hdr.Set("Cookie", cookie)
	hdr.Set("User-Agent", bageshuoUA)
	conn, err := dialWS(ctx, wsURL, hdr, nil)
	if err != nil {
		return nil, err
	}
	if err := bageshuoWaitFor(ctx, conn, "connection.ready"); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	uid := randUUID()
	startMsg, _ := json.Marshal(map[string]any{
		"v":           1,
		"type":        "utterance.start",
		"utteranceId": uid,
		"payload": map[string]any{
			"operation":        "POLISH",
			"asrLang":          "zh-CHS",
			"preRollPcmBase64": "",
		},
	})
	if err := conn.Write(ctx, websocket.MessageText, startMsg); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	if err := bageshuoWaitFor(ctx, conn, "utterance.ready"); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	readCtx, readCancel := context.WithCancel(context.Background())
	s := &bageshuoSession{
		conn:       conn,
		sessionID:  sessionID,
		uid:        uid,
		onEvent:    onEvent,
		start:      start,
		readCancel: readCancel,
		doneCh:     make(chan error, 1),
	}
	go s.readLoop(readCtx)
	return s, nil
}

type bageshuoSession struct {
	conn       *websocket.Conn
	sessionID  string
	uid        string
	onEvent    func(vktypes.TranscriptEvent)
	start      time.Time
	readCancel context.CancelFunc
	doneCh     chan error

	mu     sync.Mutex
	text   string
	sent   int
	closed bool
}

func (s *bageshuoSession) readLoop(ctx context.Context) {
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.doneCh <- err
			return
		}
		var v struct {
			Type    string `json:"type"`
			Payload struct {
				FullText string `json:"fullText"`
				Message  string `json:"message"`
				Code     string `json:"code"`
			} `json:"payload"`
		}
		if json.Unmarshal(data, &v) != nil {
			continue
		}
		switch v.Type {
		case "transcript.partial":
			t := v.Payload.FullText
			if t != "" {
				s.mu.Lock()
				changed := t != s.text
				if changed {
					s.text = t
				}
				s.mu.Unlock()
				if changed {
					emitEvent(s.onEvent, "bageshuo", s.sessionID, vktypes.EventPartial, t, "", 0, false, s.start)
				}
			}
		case "transcript.final":
			if v.Payload.FullText != "" {
				s.mu.Lock()
				s.text = v.Payload.FullText
				s.mu.Unlock()
			}
			s.doneCh <- nil
			return
		case "error":
			s.doneCh <- fmt.Errorf("bageshuo %s (%s)", v.Payload.Message, v.Payload.Code)
			return
		}
	}
}

func (s *bageshuoSession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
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

func (s *bageshuoSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	endMsg, _ := json.Marshal(map[string]any{
		"v":           1,
		"type":        "utterance.end",
		"utteranceId": s.uid,
	})
	_ = s.conn.Write(ctx, websocket.MessageText, endMsg)

	var outcome error
	select {
	case outcome = <-s.doneCh:
	case <-time.After(30 * time.Second):
		outcome = errors.New("bageshuo timeout")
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
		emitEvent(s.onEvent, "bageshuo", s.sessionID, vktypes.EventError, "", outcome.Error(), 0, true, s.start)
		return outcome
	}
	if text == "" && sent == 0 {
		err := errors.New("no audio captured")
		emitEvent(s.onEvent, "bageshuo", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
		return err
	}
	emitEvent(s.onEvent, "bageshuo", s.sessionID, vktypes.EventFinal, text, "", 0, false, s.start)
	return nil
}

func (s *bageshuoSession) Cancel() error {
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
