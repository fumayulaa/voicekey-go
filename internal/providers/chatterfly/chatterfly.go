package chatterfly

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

//go:embed chatterfly_pub.der
var pubKeyDER []byte

const (
	defaultHost    = "srss.speech.sogou.com"
	defaultPath    = "/srss/v1/speech/streaming_recognize"
	productID      = "com.tencent.inputmethod.chatterfly"
	productVersion = "1.0.9.13509"
)

type sealedConfig struct {
	Body string
	Sec  string
	Vec  string
}

func hex32() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func language() string {
	if v := strings.TrimSpace(os.Getenv("CHATTERFLY_LANG")); v != "" {
		return v
	}
	return "zh-cmn-Hans-CN"
}

func buildConfig(token string) map[string]any {
	dev := map[string]any{
		"device_category": "mac",
		"device_uuid":     hex32(),
		"device_aid":      hex32(),
		"device_qid":      hex32(),
	}
	cfgInner := map[string]any{
		"encoding":         "LINEAR16",
		"language_code":    language(),
		"model":            "default",
		"punctuation_mode": "NORMAL_PUNCTUATION",
		"convert_number":   true,
		"metadata": map[string]any{
			"client_info": map[string]any{
				"product_category": "ime",
				"product_id":       productID,
				"product_version":  productVersion,
			},
			"sdk_info":           map[string]any{"sdk_category": "mac", "sdk_id": "nsrss", "sdk_version": "1.0.0"},
			"record_device_info": dev,
			"record_os_info":     map[string]any{"os_category": "mac", "os_id": "mac", "os_version": "14.0"},
			"host_device_info":   dev,
			"host_os_info":       map[string]any{"os_category": "mac", "os_id": "mac", "os_version": "14.0"},
			"user_info":          map[string]any{"user_category": "normal", "user_id": "0"},
			"audio_info":         map[string]any{"audio_id": hex32(), "audio_slice_id": hex32()},
			"network_info":       map[string]any{"network_type": "wifi", "network_proxy_type": "none"},
			"runtime_info": map[string]any{
				"consumer_product_id": productID,
				"consumer_purpose":    "ime",
				"consumer_input_type": "voice",
			},
		},
	}
	if token != "" {
		cfgInner["auth_token"] = token
	}
	return map[string]any{
		"config":           cfgInner,
		"interim_results":  true,
		"single_utterance": false,
	}
}

// Seal encrypts plain with AES-256-CBC(PKCS7) and wraps the AES key with RSA-OAEP(SHA-256).
func Seal(plain []byte) (sealedConfig, error) {
	key := make([]byte, 32)
	iv := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return sealedConfig{}, err
	}
	if _, err := rand.Read(iv); err != nil {
		return sealedConfig{}, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return sealedConfig{}, err
	}
	bs := blk.BlockSize()
	pad := bs - (len(plain) % bs)
	padded := make([]byte, len(plain)+pad)
	copy(padded, plain)
	for i := len(plain); i < len(padded); i++ {
		padded[i] = byte(pad)
	}
	body := make([]byte, len(padded))
	cipher.NewCBCEncrypter(blk, iv).CryptBlocks(body, padded)

	parsed, err := x509.ParsePKIXPublicKey(pubKeyDER)
	if err != nil {
		return sealedConfig{}, fmt.Errorf("parse chatterfly pubkey: %w", err)
	}
	rsaPub, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return sealedConfig{}, errors.New("chatterfly pubkey is not RSA")
	}
	sec, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, rsaPub, key, nil)
	if err != nil {
		return sealedConfig{}, fmt.Errorf("wrap aes key: %w", err)
	}
	return sealedConfig{
		Body: base64.StdEncoding.EncodeToString(body),
		Sec:  base64.StdEncoding.EncodeToString(sec),
		Vec:  base64.StdEncoding.EncodeToString(iv),
	}, nil
}

// Provider implements Chatterfly (Yuanbao IME) streaming WSS ASR.
type Provider struct {
	WSURL string
	Token string
}

func NewProvider() *Provider {
	return &Provider{
		WSURL: "wss://" + defaultHost + defaultPath,
	}
}

func (p *Provider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "chatterfly",
		Name:    "Chatterfly",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:         vktypes.CodecPCM16,
			SampleRate:    16000,
			FrameMS:       20,
			LeadSilenceMS: 0,
		},
		Auth: vktypes.AuthSpec{
			Type:        "bearer",
			EnvOverride: "CHATTERFLY_TOKEN",
		},
		Net: vktypes.NetSpec{AllowedHosts: []string{defaultHost}},
	}
}

func (p *Provider) Init(cfg map[string]any, auth string) error {
	if v, ok := cfg["ws_url"].(string); ok && strings.TrimSpace(v) != "" {
		p.WSURL = strings.TrimSpace(v)
	}
	if strings.TrimSpace(auth) != "" {
		p.Token = strings.TrimSpace(auth)
	}
	return nil
}

var sharedHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   false,
		TLSClientConfig: &tls.Config{
			ClientSessionCache: tls.NewLRUClientSessionCache(64),
		},
	},
	Timeout: 10 * time.Second,
}

func (p *Provider) Prewarm(ctx context.Context) error {
	u, err := url.Parse(p.WSURL)
	if err != nil || u.Host == "" {
		return nil
	}
	scheme := "https"
	if u.Scheme == "ws" {
		scheme = "http"
	}
	wCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(wCtx, http.MethodHead, scheme+"://"+u.Host+"/", nil)
	if err != nil {
		return nil
	}
	resp, err := sharedHTTPClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return nil
}
func (p *Provider) VerifyAuth(_ context.Context, _ string) error { return nil }
func (p *Provider) Close() error                             { return nil }

func (p *Provider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	token := p.Token
	if token == "" {
		token = strings.TrimSpace(os.Getenv("CHATTERFLY_TOKEN"))
	}
	cfgBytes, err := json.Marshal(buildConfig(token))
	if err != nil {
		return nil, err
	}
	sealed, err := Seal(cfgBytes)
	if err != nil {
		return nil, err
	}
	hdr := http.Header{}
	hdr.Set("X-Srss-Cipher-Key-Type", "1")
	hdr.Set("X-Srss-Cipher-Key-Sec", sealed.Sec)
	hdr.Set("X-Srss-Cipher-Key-Vec", sealed.Vec)
	if token != "" {
		hdr.Set("Authorization", "Bearer "+token)
	}
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dialCtx, p.WSURL, &websocket.DialOptions{
		HTTPClient: sharedHTTPClient,
		HTTPHeader: hdr,
	})
	cancel()
	if err != nil {
		return nil, fmt.Errorf("chatterfly dial: %w", err)
	}
	conn.SetReadLimit(16 << 20)
	if err := conn.Write(ctx, websocket.MessageText, []byte(sealed.Body)); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	readCtx, readCancel := context.WithCancel(context.Background())
	s := &session{
		conn:       conn,
		sessionID:  sessionID,
		onEvent:    onEvent,
		start:      time.Now(),
		readCancel: readCancel,
		doneCh:     make(chan error, 1),
	}
	go s.readLoop(readCtx)
	return s, nil
}

type session struct {
	conn       *websocket.Conn
	sessionID  string
	onEvent    func(vktypes.TranscriptEvent)
	start      time.Time
	readCancel context.CancelFunc
	doneCh     chan error

	mu     sync.Mutex
	text   string
	sent   int
	closed bool
}

func (s *session) readLoop(ctx context.Context) {
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.doneCh <- err
			return
		}
		var v struct {
			Error *struct {
				Code    int64  `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Results []struct {
				IsFinal      bool `json:"is_final"`
				Alternatives []struct {
					Transcript string `json:"transcript"`
				} `json:"alternatives"`
			} `json:"results"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			continue
		}
		if v.Error != nil {
			msg := v.Error.Message
			if msg == "" {
				msg = "识别失败"
			}
			s.doneCh <- fmt.Errorf("chatterfly %s (%d)", msg, v.Error.Code)
			return
		}
		var sb strings.Builder
		isFinal := false
		for _, r := range v.Results {
			if len(r.Alternatives) > 0 {
				sb.WriteString(r.Alternatives[0].Transcript)
			}
			if r.IsFinal {
				isFinal = true
			}
		}
		t := sb.String()
		s.mu.Lock()
		changed := t != s.text
		if changed {
			s.text = t
		}
		s.mu.Unlock()
		if changed && s.onEvent != nil {
			s.onEvent(vktypes.TranscriptEvent{
				ProviderID: "chatterfly",
				SessionID:  s.sessionID,
				Type:       vktypes.EventPartial,
				Text:       t,
				LatencyMS:  time.Since(s.start).Milliseconds(),
			})
		}
		if isFinal {
			s.doneCh <- nil
			return
		}
	}
}

func (s *session) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	var raw []byte
	if len(frame.RawBytes) > 0 {
		raw = frame.RawBytes
	} else if len(frame.PCM16) > 0 {
		raw = make([]byte, len(frame.PCM16)*2)
		for i, v := range frame.PCM16 {
			binary.LittleEndian.PutUint16(raw[i*2:], uint16(v))
		}
	}
	s.sent += len(raw)
	s.mu.Unlock()
	if len(raw) == 0 {
		return nil
	}
	return s.conn.Write(ctx, websocket.MessageBinary, raw)
}

func (s *session) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	_ = s.conn.Write(ctx, websocket.MessageText, []byte("{}"))

	var outcome error
	select {
	case outcome = <-s.doneCh:
	case <-time.After(30 * time.Second):
		outcome = errors.New("chatterfly timeout")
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
		if s.onEvent != nil {
			s.onEvent(vktypes.TranscriptEvent{
				ProviderID: "chatterfly",
				SessionID:  s.sessionID,
				Type:       vktypes.EventError,
				Message:    outcome.Error(),
				Retryable:  true,
				LatencyMS:  time.Since(s.start).Milliseconds(),
			})
		}
		return outcome
	}
	if text == "" && sent == 0 {
		err := errors.New("no audio captured")
		if s.onEvent != nil {
			s.onEvent(vktypes.TranscriptEvent{
				ProviderID: "chatterfly",
				SessionID:  s.sessionID,
				Type:       vktypes.EventError,
				Message:    err.Error(),
				LatencyMS:  time.Since(s.start).Milliseconds(),
			})
		}
		return err
	}
	if s.onEvent != nil {
		s.onEvent(vktypes.TranscriptEvent{
			ProviderID: "chatterfly",
			SessionID:  s.sessionID,
			Type:       vktypes.EventFinal,
			Text:       text,
			LatencyMS:  time.Since(s.start).Milliseconds(),
		})
	}
	return nil
}

func (s *session) Cancel() error {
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
