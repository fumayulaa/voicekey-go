package providers

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"io"
	"crypto/tls"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/providers/chatterfly"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// AllBuiltinProviders returns all 9 built-in cloud ASR providers configured with dataDir.
func AllBuiltinProviders(dataDir string) []vktypes.Provider {
	return []vktypes.Provider{
		NewDoubaoProvider(dataDir),
		NewWeTypeProvider(dataDir),
		NewQwenProvider(dataDir),
		NewBaiduProvider(dataDir),
		NewSogouProvider(dataDir),
		NewIflytekProvider(),
		chatterfly.NewProvider(),
		NewQwenAppProvider(dataDir),
		NewBageshuoProvider(dataDir),
	}
}

func nowMS() int64 {
	return time.Now().UnixMilli()
}

func randLower(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

func randHex(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func randUUIDSimple() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}

func isCJK(r rune) bool {
	return (r >= 0x2E80 && r <= 0x9FFF) || (r >= 0xF900 && r <= 0xFAFF) || (r >= 0xFF00 && r <= 0xFFEF)
}

// JoinSentences joins non-empty parts, inserting a space when adjacent runes are non-CJK.
func JoinSentences(parts []string) string {
	var b strings.Builder
	var lastRune rune
	hasLast := false
	for _, t := range parts {
		if t == "" {
			continue
		}
		firstRune, _ := utf8.DecodeRuneInString(t)
		if hasLast && !isCJK(lastRune) && !isCJK(firstRune) {
			b.WriteByte(' ')
		}
		b.WriteString(t)
		lastRune, _ = utf8.DecodeLastRuneInString(t)
		hasLast = true
	}
	return b.String()
}

func pcmBytes(frame vktypes.EncodedFrame) []byte {
	if len(frame.RawBytes) > 0 {
		out := make([]byte, len(frame.RawBytes))
		copy(out, frame.RawBytes)
		return out
	}
	if len(frame.PCM16) == 0 {
		return nil
	}
	out := make([]byte, len(frame.PCM16)*2)
	for i, s := range frame.PCM16 {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out
}

var sharedWSTransport = &http.Transport{
	Proxy:               http.ProxyFromEnvironment,
	MaxIdleConns:        16,
	MaxIdleConnsPerHost: 4,
	IdleConnTimeout:     90 * time.Second,
	ForceAttemptHTTP2:   false,
	TLSClientConfig: &tls.Config{
		ClientSessionCache: tls.NewLRUClientSessionCache(64),
	},
}

var sharedWSHTTPClient = &http.Client{
	Transport: sharedWSTransport,
	Timeout:   10 * time.Second,
}

// CloseIdleConnections releases idle outbound HTTP/TLS keep-alive sockets while
// preserving the in-memory TLS session ticket cache for fast next-utterance resumption.
func CloseIdleConnections() {
	sharedWSTransport.CloseIdleConnections()
	http.DefaultClient.CloseIdleConnections()
}

func dialWS(ctx context.Context, rawURL string, headers http.Header, subprotocols []string) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	opts := &websocket.DialOptions{
		HTTPClient:   sharedWSHTTPClient,
		HTTPHeader:   headers,
		Subprotocols: subprotocols,
	}
	conn, _, err := websocket.Dial(dialCtx, rawURL, opts)
	if err != nil {
		return nil, fmt.Errorf("websocket dial %s: %w", rawURL, err)
	}
	conn.SetReadLimit(16 << 20)
	return conn, nil
}

func warmOrigin(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return err
	}
	scheme := u.Scheme
	switch scheme {
	case "wss":
		scheme = "https"
	case "ws":
		scheme = "http"
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodHead, scheme+"://"+u.Host+"/", nil)
	if err != nil {
		return err
	}
	resp, err := sharedWSHTTPClient.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func queryEncodeRFC3986(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func cfgString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	if v, ok := cfg[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func emitEvent(onEvent func(vktypes.TranscriptEvent), providerID, sessionID string, typ vktypes.EventType, text, msg string, code int, retryable bool, start time.Time) {
	if onEvent == nil {
		return
	}
	onEvent(vktypes.TranscriptEvent{
		ProviderID: providerID,
		SessionID:  sessionID,
		Type:       typ,
		Text:       text,
		Message:    msg,
		Code:       code,
		Retryable:  retryable,
		LatencyMS:  time.Since(start).Milliseconds(),
	})
}

var errAuthExpired = errors.New("auth expired")
