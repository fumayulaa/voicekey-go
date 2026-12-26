package providers

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/fumayulaa/voicekey-go/internal/pb"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	qwenVE        = "1.2.35.46"
	qwenOrigin    = "https://www.qianwen.com"
	qwenHMACKey   = "2d473b000fdb53e617446f805d4eaaacbb324bd16ee9f6d8237abd0ab79c5e48"
	qwenAESKey    = "a0a6237b2b735a54"
	qwenUA        = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15 TONGYI_DESKTOP/0.1.0 QuarkPC/ime_voice"
	qwenChunkSize = 3840 // 120ms @ 16kHz 16-bit mono
	qwenCacheFile = "qwen.json"
	qwenWSURL     = "wss://voice-input.qianwen.com/ws/v1/voice"
)

type qwenDevice struct {
	UTDID string `json:"utdid"`
}

func loadQwenUTDID(dataDir string) string {
	var d qwenDevice
	if err := settings.LoadCache(dataDir, qwenCacheFile, &d); err == nil && d.UTDID != "" {
		return d.UTDID
	}
	u := "VK" + strings.ToUpper(randUUIDSimple()[:20])
	_ = settings.SaveCache(dataDir, qwenCacheFile, qwenDevice{UTDID: u})
	return u
}

type qwenAuth struct {
	ut   string
	chid string
	reqt string
	sign string
}

func makeQwenAuth(dataDir string) (qwenAuth, error) {
	utdid := loadQwenUTDID(dataDir)
	blk, err := aes.NewCipher([]byte(qwenAESKey))
	if err != nil {
		return qwenAuth{}, err
	}
	bs := blk.BlockSize()
	pad := bs - (len(utdid) % bs)
	plain := make([]byte, len(utdid)+pad)
	copy(plain, utdid)
	for i := len(utdid); i < len(plain); i++ {
		plain[i] = byte(pad)
	}
	enc := make([]byte, len(plain))
	cipher.NewCBCEncrypter(blk, []byte(qwenAESKey)).CryptBlocks(enc, plain)

	packed := append([]byte{0x4e, 0xa4}, enc...)
	ut := base64.StdEncoding.EncodeToString(packed)
	chid := randUUID() + "_1"
	reqt := strconv.FormatInt(nowMS(), 10)
	mac := hmac.New(sha1.New, []byte(qwenHMACKey))
	mac.Write([]byte(ut + qwenVE + chid + reqt))
	sign := "4ea4" + hex.EncodeToString(mac.Sum(nil))
	return qwenAuth{ut: ut, chid: chid, reqt: reqt, sign: sign}, nil
}

func (a qwenAuth) headers() http.Header {
	h := http.Header{}
	h.Set("Cache-Control", "no-cache")
	h.Set("User-Agent", qwenUA)
	h.Set("Origin", qwenOrigin)
	h.Set("clt-acs-ut", queryEncodeRFC3986(a.ut))
	h.Set("clt-acs-ve", qwenVE)
	h.Set("clt-acs-kp", "")
	h.Set("clt-acs-reqt", a.reqt)
	h.Set("clt-acs-wsgnver", "1")
	h.Set("clt-acs-request-params", "chid")
	h.Set("clt-acs-sign", a.sign)
	h.Set("clt-acs-caer", "tlbe")
	h.Set("x-wpk-reqid", a.chid)
	return h
}

func (a qwenAuth) query() string {
	return fmt.Sprintf("chid=%s&biz_id=ai_qwen_input&from=kkframenew_quark_asr&uc_param_str=vepffrprsvchut&ut=%s&ve=%s&pf=8002&pr=qwen&fr=mac&sv=release&ch=qianwen-ime",
		a.chid, queryEncodeRFC3986(a.ut), qwenVE)
}

type qwenConn struct {
	mu        sync.Mutex
	auth      qwenAuth
	conn      *websocket.Conn
	dead      bool
	sessionID string
	roundID   string
	attached  bool
}

func (c *qwenConn) isDead() bool {
	c.mu.Lock()
	d := c.dead
	c.mu.Unlock()
	return d
}

func (c *qwenConn) markDead() {
	c.mu.Lock()
	c.dead = true
	c.mu.Unlock()
}

func openQwenConn(ctx context.Context, dataDir, wsURL string) (*qwenConn, error) {
	auth, err := makeQwenAuth(dataDir)
	if err != nil {
		return nil, err
	}
	conn, err := dialWS(ctx, wsURL+"?"+auth.query(), auth.headers(), nil)
	if err != nil {
		return nil, err
	}
	return &qwenConn{auth: auth, conn: conn}, nil
}

func (c *qwenConn) close() {
	c.markDead()
	if c.conn != nil {
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
	}
}

func (c *qwenConn) noteSession(id, round string) {
	c.mu.Lock()
	c.sessionID = id
	if round != "" {
		c.roundID = round
	} else {
		c.roundID = "ro_" + id + "_0"
	}
	c.attached = true
	c.mu.Unlock()
}

func (c *qwenConn) setRoundID(round string) {
	c.mu.Lock()
	c.roundID = round
	c.mu.Unlock()
}

func (c *qwenConn) ids() (sessID, roundID string, attached bool) {
	c.mu.Lock()
	sessID, roundID, attached = c.sessionID, c.roundID, c.attached
	c.mu.Unlock()
	return
}

func (c *qwenConn) reset() {
	c.mu.Lock()
	c.attached = false
	c.sessionID = ""
	c.roundID = ""
	c.mu.Unlock()
}

func (c *qwenConn) attachPacket() []byte {
	reqt := strconv.FormatInt(nowMS(), 10)
	asrJSON, _ := json.Marshal(map[string]any{
		"body": map[string]any{
			"bitDepth":        "16",
			"channel":         "mono",
			"format":          "pcm",
			"maxEndSilence":   "180000",
			"maxStartSilence": "180000",
			"sampleRate":      "16000",
			"type":            "manualStreamStop",
		},
		"chid":   c.auth.chid,
		"header": map[string]any{"clt-acs-reqt": reqt, "ai_polish_mode": "off"},
		"param":  map[string]any{},
		"route":  "/app/live/init",
	})
	pipeJSON, _ := json.Marshal(map[string]any{
		"biz_data":        map[string]any{},
		"biz_id":          "ai_command",
		"chat_client":     "native",
		"client_tm":       reqt,
		"endpoint_config": map[string]any{},
		"from":            "kkframenew_quark_asr",
		"scene":           "voice_input_assistant",
		"ai_polish_mode":  "off",
	})
	return pb.New().
		S(1, "/voice_assistant/channel/attach").
		S(2, c.auth.chid).
		KV(3, "clt-acs-reqt", reqt).
		KV(5, "asrConfig", string(asrJSON)).
		KV(5, "pipelineContext", string(pipeJSON)).
		KV(5, "trigger", "local_device").
		Bytes()
}

func (c *qwenConn) base(route string) *pb.Buf {
	sid, rid, _ := c.ids()
	return pb.New().
		S(1, route).
		S(2, c.auth.chid).
		KV(3, "clt-acs-reqt", strconv.FormatInt(nowMS(), 10)).
		KV(4, "roundId", rid).
		KV(4, "sessionId", sid)
}

func (c *qwenConn) asrSend(pcm []byte) []byte {
	audio := pb.New().S(1, "audio").S(2, "pcm").B(3, pcm)
	return c.base("/voice_assistant/channel/asr/send").KV(5, "streamInputState", "process").M(6, audio).Bytes()
}

func (c *qwenConn) asrComplete() []byte {
	return c.base("/voice_assistant/channel/asr/complete").Bytes()
}

func (c *qwenConn) ensureAttach(ctx context.Context) error {
	if sid, _, att := c.ids(); att && sid != "" {
		return nil
	}
	if err := c.conn.Write(ctx, websocket.MessageBinary, c.attachPacket()); err != nil {
		c.markDead()
		return err
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if sid, _, _ := c.ids(); sid != "" {
			break
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, data, err := c.conn.Read(readCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				c.markDead()
				return ctx.Err()
			}
			continue
		}
		var v struct {
			Data struct {
				SessionID string `json:"sessionId"`
				RoundID   string `json:"roundId"`
			} `json:"data"`
		}
		if json.Unmarshal(data, &v) == nil && v.Data.SessionID != "" {
			c.noteSession(v.Data.SessionID, v.Data.RoundID)
		}
	}
	if sid, _, _ := c.ids(); sid == "" {
		c.markDead()
		return errors.New("qwen attach missing sessionId")
	}
	return nil
}

func qwenWalkText(v any, onText func(string)) {
	switch x := v.(type) {
	case map[string]any:
		if content, ok := x["content"].(map[string]any); ok {
			if t, ok := content["text"].(string); ok && t != "" {
				onText(t)
			}
		}
		for k, val := range x {
			if s, ok := val.(string); ok && s != "" && (k == "translatedText" || k == "translated_text") {
				continue
			}
			qwenWalkText(val, onText)
		}
	case []any:
		for _, item := range x {
			qwenWalkText(item, onText)
		}
	}
}

// QwenProvider implements the Qwen IME cloud ASR provider.
type QwenProvider struct {
	DataDir string
	WSURL   string

	mu   sync.Mutex
	conn *qwenConn
}

func NewQwenProvider(dataDir string) *QwenProvider {
	return &QwenProvider{
		DataDir: dataDir,
		WSURL:   qwenWSURL,
	}
}

func (p *QwenProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "qwen",
		Name:    "千问输入法",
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
		Net:  vktypes.NetSpec{AllowedHosts: []string{"voice-input.qianwen.com"}},
	}
}

func (p *QwenProvider) Init(cfg map[string]any, _ string) error {
	if v := cfgString(cfg, "ws_url"); v != "" {
		p.WSURL = v
	}
	return nil
}

func (p *QwenProvider) VerifyAuth(_ context.Context, _ string) error { return nil }

func (p *QwenProvider) Prewarm(ctx context.Context) error {
	p.mu.Lock()
	if p.conn != nil && !p.conn.isDead() {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	c, err := openQwenConn(ctx, p.DataDir, p.WSURL)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.conn == nil || p.conn.isDead() {
		p.conn = c
	} else {
		c.close()
	}
	p.mu.Unlock()
	return nil
}

func (p *QwenProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		p.conn.close()
		p.conn = nil
	}
	return nil
}

func (p *QwenProvider) take(ctx context.Context, fresh bool) (*qwenConn, bool, error) {
	if !fresh {
		p.mu.Lock()
		c := p.conn
		p.conn = nil
		p.mu.Unlock()
		if c != nil && !c.isDead() {
			return c, true, nil
		}
	}
	c, err := openQwenConn(ctx, p.DataDir, p.WSURL)
	if err != nil {
		_ = settings.RemoveCache(p.DataDir, qwenCacheFile)
		return nil, false, err
	}
	return c, false, nil
}

func (p *QwenProvider) put(c *qwenConn) {
	if c == nil || c.isDead() {
		return
	}
	c.reset()
	p.mu.Lock()
	if p.conn == nil || p.conn.isDead() {
		p.conn = c
	} else {
		c.close()
	}
	p.mu.Unlock()
}

func (p *QwenProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	c, reused, err := p.take(ctx, false)
	if err != nil {
		return nil, err
	}
	if err := c.ensureAttach(ctx); err != nil {
		if !reused {
			c.close()
			return nil, err
		}
		c.close()
		c, _, err = p.take(ctx, true)
		if err != nil {
			return nil, err
		}
		if err := c.ensureAttach(ctx); err != nil {
			c.close()
			return nil, err
		}
	}
	readCtx, readCancel := context.WithCancel(context.Background())
	s := &qwenSession{
		p:          p,
		c:          c,
		sessionID:  sessionID,
		onEvent:    onEvent,
		start:      time.Now(),
		readCancel: readCancel,
		doneCh:     make(chan struct{}),
		readExit:   make(chan struct{}),
	}
	go s.readLoop(readCtx)
	return s, nil
}

type qwenSession struct {
	p          *QwenProvider
	c          *qwenConn
	sessionID  string
	onEvent    func(vktypes.TranscriptEvent)
	start      time.Time
	readCancel context.CancelFunc
	doneCh     chan struct{}
	readExit   chan struct{}

	mu      sync.Mutex
	pcm     []byte
	asr     string
	asrDone bool
	closed  bool
}

func (s *qwenSession) handlePayload(data []byte) {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return
	}
	if m, ok := raw.(map[string]any); ok {
		if dm, ok := m["data"].(map[string]any); ok {
			if sid, ok := dm["sessionId"].(string); ok && sid != "" {
				if m["route"] == "/voice_assistant/channel/attach" {
					rnd, _ := dm["roundId"].(string)
					s.c.noteSession(sid, rnd)
				}
				if nr, ok := dm["newRoundId"].(string); ok && nr != "" {
					s.mu.Lock()
					s.c.setRoundID(nr)
					if !s.asrDone {
						s.asrDone = true
						close(s.doneCh)
					}
					s.mu.Unlock()
				}
			}
		}
	}
	qwenWalkText(raw, func(t string) {
		s.mu.Lock()
		changed := t != s.asr
		s.asr = t
		s.mu.Unlock()
		if changed {
			emitEvent(s.onEvent, "qwen", s.sessionID, vktypes.EventPartial, t, "", 0, false, s.start)
		}
	})
}

func (s *qwenSession) readLoop(ctx context.Context) {
	defer close(s.readExit)
	for {
		_, data, err := s.c.conn.Read(ctx)
		if err != nil {
			return
		}
		s.handlePayload(data)
	}
}

func (s *qwenSession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.pcm = append(s.pcm, pcmBytes(frame)...)
	var chunks [][]byte
	for len(s.pcm) >= qwenChunkSize {
		ch := make([]byte, qwenChunkSize)
		copy(ch, s.pcm[:qwenChunkSize])
		s.pcm = s.pcm[qwenChunkSize:]
		chunks = append(chunks, ch)
	}
	s.mu.Unlock()

	for _, ch := range chunks {
		if err := s.c.conn.Write(ctx, websocket.MessageBinary, s.c.asrSend(ch)); err != nil {
			s.c.markDead()
			return err
		}
	}
	return nil
}

func (s *qwenSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	rem := s.pcm
	s.pcm = nil
	s.mu.Unlock()

	if len(rem) > 0 {
		padded := make([]byte, qwenChunkSize)
		copy(padded, rem)
		if err := s.c.conn.Write(ctx, websocket.MessageBinary, s.c.asrSend(padded)); err != nil {
			s.c.close()
			s.readCancel()
			<-s.readExit
			return err
		}
	}
	if err := s.c.conn.Write(ctx, websocket.MessageBinary, s.c.asrComplete()); err != nil {
		s.c.close()
		s.readCancel()
		<-s.readExit
		return err
	}
	select {
	case <-s.doneCh:
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
	}
	s.readCancel()
	<-s.readExit
	s.p.put(s.c)

	s.mu.Lock()
	text := s.asr
	s.mu.Unlock()
	if text == "" {
		err := errors.New("qwen returned empty transcript")
		emitEvent(s.onEvent, "qwen", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
		return err
	}
	emitEvent(s.onEvent, "qwen", s.sessionID, vktypes.EventFinal, text, "", 0, false, s.start)
	return nil
}

func (s *qwenSession) Cancel() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.pcm = nil
	s.mu.Unlock()
	s.readCancel()
	s.c.close()
	<-s.readExit
	return nil
}
