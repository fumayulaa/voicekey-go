package providers

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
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
	"github.com/fumayulaa/voicekey-go/internal/pb"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	doubaoWSURL          = "wss://frontier-audio-ime-ws.doubao.com/ocean/api/v1/ws"
	doubaoDeviceRegURL   = "https://log-klink.zijieapi.com/service/2/device_register/"
	doubaoOKStatus       = 20_000_000
	doubaoAppKey         = "OrnqKvSSrs"
	doubaoFrameFirst     = 1
	doubaoFrameMiddle    = 3
	doubaoFrameLast      = 9
	doubaoCacheFile      = "doubao.json"
	doubaoReplayInterval = 5 * time.Millisecond
)

var doubaoPhones = [][7]string{
	{"google", "Pixel 7 Pro", "16", "36", "BP2A.250605.031.A2", "1080*2340", "420"},
	{"google", "Pixel 8", "15", "35", "AP4A.250205.002", "1080*2400", "420"},
	{"google", "Pixel 9", "15", "35", "AP4A.250205.002", "1080*2424", "420"},
	{"google", "Pixel 6", "14", "34", "AP2A.240805.005", "1080*2400", "420"},
	{"samsung", "SM-S9210", "14", "34", "UP1A.231005.007", "1080*2340", "480"},
	{"samsung", "SM-S9280", "14", "34", "UP1A.231005.007", "1080*2340", "450"},
	{"samsung", "SM-S9180", "14", "34", "UP1A.231005.007", "1080*2316", "450"},
	{"Xiaomi", "23127PN0CC", "14", "34", "UKQ1.230804.001", "1200*2670", "440"},
	{"Xiaomi", "2211133C", "14", "34", "UKQ1.230804.001", "1080*2400", "440"},
	{"Xiaomi", "24129PN74C", "15", "35", "AQ3A.240912.001", "1200*2670", "440"},
	{"Redmi", "23090RA98C", "14", "34", "UKQ1.231003.002", "1220*2712", "440"},
	{"Redmi", "23113RKC6C", "14", "34", "UKQ1.231003.002", "1440*3200", "560"},
	{"vivo", "V2309A", "14", "34", "UP1A.231005.007", "1260*2800", "480"},
	{"vivo", "V2324A", "14", "34", "UP1A.231005.007", "1260*2800", "480"},
	{"OPPO", "PHZ110", "14", "34", "UKQ1.231108.001", "1264*2780", "480"},
	{"OnePlus", "PJD110", "14", "34", "UKQ1.230924.001", "1440*3168", "560"},
	{"OnePlus", "PJE110", "14", "34", "UKQ1.230924.001", "1264*2780", "480"},
}

type doubaoPhone struct {
	Brand      string `json:"brand"`
	Model      string `json:"model"`
	OS         string `json:"os"`
	API        string `json:"api"`
	Build      string `json:"build"`
	Resolution string `json:"resolution"`
	DPI        string `json:"dpi"`
}

func randomDoubaoPhone() doubaoPhone {
	var b [4]byte
	_, _ = rand.Read(b[:])
	idx := int(binary.LittleEndian.Uint32(b[:])) % len(doubaoPhones)
	p := doubaoPhones[idx]
	return doubaoPhone{Brand: p[0], Model: p[1], OS: p[2], API: p[3], Build: p[4], Resolution: p[5], DPI: p[6]}
}

func (p doubaoPhone) ua() string {
	return fmt.Sprintf("com.bytedance.android.doubaoime/100406010 (Linux; U; Android %s; en_US; %s; Build/%s; Cronet/TTNetVersion:94cf429a 2025-11-17 QuicVersion:1f89f732 2025-05-08)", p.OS, p.Model, p.Build)
}

func (p doubaoPhone) params() url.Values {
	q := url.Values{}
	q.Set("aid", "401734")
	q.Set("app_name", "oime")
	q.Set("channel", "official")
	q.Set("version_code", "100406010")
	q.Set("version_name", "1.4.6")
	q.Set("manifest_version_code", "100406010")
	q.Set("update_version_code", "100406010")
	q.Set("package", "com.bytedance.android.doubaoime")
	q.Set("device_platform", "android")
	q.Set("os", "android")
	q.Set("os_api", p.API)
	q.Set("os_version", p.OS)
	q.Set("device_type", p.Model)
	q.Set("device_brand", p.Brand)
	q.Set("device_model", p.Model)
	q.Set("resolution", p.Resolution)
	q.Set("dpi", p.DPI)
	q.Set("language", "zh")
	q.Set("timezone", "8")
	q.Set("access", "wifi")
	q.Set("rom", p.Build)
	q.Set("rom_version", p.Build)
	return q
}

type doubaoDevice struct {
	DID   string      `json:"did"`
	Phone doubaoPhone `json:"phone"`
}

func doubaoEncodeRequest(token, method, payload string, audio []byte, rid string, frame uint64) []byte {
	b := pb.New()
	if token != "" {
		b.S(2, token)
	}
	b.S(3, "ASR").S(5, method)
	if payload != "" {
		b.S(6, payload)
	}
	if len(audio) > 0 {
		b.B(7, audio)
	}
	b.S(8, rid)
	if frame != 0 {
		b.V(9, frame)
	}
	return b.Bytes()
}

type doubaoResponse struct {
	Event   string
	Status  int64
	Message string
	Result  string
}

func doubaoParseResponse(data []byte) (doubaoResponse, error) {
	f, err := pb.Parse(data)
	if err != nil {
		return doubaoResponse{}, err
	}
	ev, _ := f.String(4)
	st, _ := f.Varint(5)
	msg, _ := f.String(6)
	res, _ := f.String(7)
	return doubaoResponse{
		Event:   ev,
		Status:  int64(int32(st)),
		Message: msg,
		Result:  res,
	}, nil
}

type doubaoTranscript struct {
	sentences map[int64]string
	current   string
	nextIndex int64
}

func newDoubaoTranscript() *doubaoTranscript {
	return &doubaoTranscript{sentences: map[int64]string{}}
}

func (t *doubaoTranscript) result() string {
	keys := make([]int64, 0, len(t.sentences))
	for k := range t.sentences {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	parts := make([]string, 0, len(keys)+1)
	for _, k := range keys {
		parts = append(parts, t.sentences[k])
	}
	if t.current != "" {
		parts = append(parts, t.current)
	}
	return JoinSentences(parts)
}

func (t *doubaoTranscript) update(rawJSON string) (string, bool) {
	var v struct {
		Results []struct {
			Text          string `json:"text"`
			Index         *int64 `json:"index"`
			IsInterim     *bool  `json:"is_interim"`
			IsVADFinished *bool  `json:"is_vad_finished"`
			Extra         struct {
				NonstreamResult bool `json:"nonstream_result"`
			} `json:"extra"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &v); err != nil || len(v.Results) == 0 {
		return "", false
	}
	hasIndex := false
	for _, r := range v.Results {
		if r.Index != nil {
			hasIndex = true
			break
		}
	}
	if !hasIndex {
		text := v.Results[0].Text
		if text == "" {
			return "", false
		}
		t.sentences = map[int64]string{}
		t.current = text
		return t.current, true
	}
	for _, r := range v.Results {
		if r.Text == "" {
			continue
		}
		fin := r.Extra.NonstreamResult || (r.IsInterim != nil && !*r.IsInterim && r.IsVADFinished != nil && *r.IsVADFinished)
		if fin {
			idx := t.nextIndex
			if r.Index != nil {
				idx = *r.Index
			}
			t.sentences[idx] = r.Text
			if idx+1 > t.nextIndex {
				t.nextIndex = idx + 1
			}
			t.current = ""
		} else {
			t.current = r.Text
		}
	}
	return t.result(), true
}

// DoubaoProvider implements the Doubao IME streaming protobuf-over-WSS ASR provider.
type DoubaoProvider struct {
	DataDir               string
	WSURL                 string
	DeviceRegURL          string
	AppKey                string
	EnableSpeechRejection bool
	EnableASRThreePass    bool
	HTTPClient            *http.Client
}

func NewDoubaoProvider(dataDir string) *DoubaoProvider {
	return &DoubaoProvider{
		DataDir:            dataDir,
		WSURL:              doubaoWSURL,
		DeviceRegURL:       doubaoDeviceRegURL,
		EnableASRThreePass: true,
		HTTPClient:         sharedWSHTTPClient,
	}
}

func (p *DoubaoProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "doubao",
		Name:    "豆包输入法",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:      vktypes.CodecOpus,
			SampleRate: 16000,
			FrameMS:       20,
			LeadSilenceMS: 200,
			OpusApp:    vktypes.OpusAppVoIP,
			Bitrate:    24000,
			Complexity: 5,
		},
		Auth: vktypes.AuthSpec{Type: "none"},
		Net:  vktypes.NetSpec{AllowedHosts: []string{"frontier-audio-ime-ws.doubao.com", "log-klink.zijieapi.com"}},
	}
}

func (p *DoubaoProvider) Init(cfg map[string]any, _ string) error {
	if v := cfgString(cfg, "ws_url"); v != "" {
		p.WSURL = v
	}
	if v := cfgString(cfg, "device_reg_url"); v != "" {
		p.DeviceRegURL = v
	}
	if v := cfgString(cfg, "app_key"); v != "" {
		p.AppKey = v
	}
	if v, ok := cfg["enable_speech_rejection"].(bool); ok {
		p.EnableSpeechRejection = v
	}
	if v, ok := cfg["enable_asr_threepass"].(bool); ok {
		p.EnableASRThreePass = v
	}
	return nil
}

func (p *DoubaoProvider) appKey() string {
	if strings.TrimSpace(p.AppKey) != "" {
		return strings.TrimSpace(p.AppKey)
	}
	return doubaoAppKey
}

func (p *DoubaoProvider) Prewarm(ctx context.Context) error {
	go func() {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, _ = p.loadDevice(dctx)
	}()
	wsURL := p.WSURL
	if wsURL == "" {
		wsURL = doubaoWSURL
	}
	return warmOrigin(ctx, wsURL)
}
func (p *DoubaoProvider) VerifyAuth(_ context.Context, _ string) error { return nil }
func (p *DoubaoProvider) Close() error                             { return nil }

func (p *DoubaoProvider) loadDevice(ctx context.Context) (doubaoDevice, error) {
	var d doubaoDevice
	if err := settings.LoadCache(p.DataDir, doubaoCacheFile, &d); err == nil && d.DID != "" && d.DID != "0" {
		if d.Phone.Model == "" {
			p0 := doubaoPhones[0]
			d.Phone = doubaoPhone{Brand: p0[0], Model: p0[1], OS: p0[2], API: p0[3], Build: p0[4], Resolution: p0[5], DPI: p0[6]}
		}
		return d, nil
	}
	d, err := p.registerDevice(ctx)
	if err != nil {
		return doubaoDevice{}, err
	}
	_ = settings.SaveCache(p.DataDir, doubaoCacheFile, d)
	return d, nil
}

func (p *DoubaoProvider) resetDevice() {
	_ = settings.RemoveCache(p.DataDir, doubaoCacheFile)
}

func (p *DoubaoProvider) registerDevice(ctx context.Context) (doubaoDevice, error) {
	phone := randomDoubaoPhone()
	cdid := randUUID()
	now := nowMS()
	nowStr := strconv.FormatInt(now, 10)
	q := phone.params()

	header := map[string]any{}
	for k, vals := range q {
		if len(vals) > 0 {
			header[k] = vals[0]
		}
	}
	openudidBytes := make([]byte, 8)
	_, _ = rand.Read(openudidBytes)
	header["device_id"] = 0
	header["install_id"] = 0
	header["cdid"] = cdid
	header["openudid"] = hex.EncodeToString(openudidBytes)
	header["clientudid"] = randUUID()
	header["region"] = "CN"
	header["tz_name"] = "Asia/Shanghai"
	header["tz_offset"] = 28800
	header["sim_region"] = "cn"
	header["carrier_region"] = "cn"
	header["cpu_abi"] = "arm64-v8a"
	header["build_serial"] = "unknown"
	header["not_request_sender"] = 0
	header["sig_hash"] = ""
	header["google_aid"] = ""
	header["mc"] = ""
	header["serial_number"] = ""

	bodyBytes, err := json.Marshal(map[string]any{
		"magic_tag": "ss_app_log",
		"header":    header,
		"_gen_time": now,
	})
	if err != nil {
		return doubaoDevice{}, err
	}

	q.Set("ssmix", "a")
	q.Set("_rticket", nowStr)
	q.Set("cdid", cdid)
	q.Set("ac", "wifi")
	regURL := p.DeviceRegURL + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, regURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return doubaoDevice{}, err
	}
	req.Header.Set("User-Agent", phone.ua())
	req.Header.Set("Content-Type", "application/json")
	hc := p.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return doubaoDevice{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return doubaoDevice{}, fmt.Errorf("doubao device register HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return doubaoDevice{}, err
	}
	var reg struct {
		DeviceIDStr string `json:"device_id_str"`
		DeviceID    uint64 `json:"device_id"`
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		return doubaoDevice{}, err
	}
	did := reg.DeviceIDStr
	if did == "" && reg.DeviceID > 0 {
		did = strconv.FormatUint(reg.DeviceID, 10)
	}
	if did == "" || did == "0" {
		return doubaoDevice{}, errors.New("doubao device register rejected")
	}
	return doubaoDevice{DID: did, Phone: phone}, nil
}

type doubaoConn struct {
	conn *websocket.Conn
	rid  string
}

func (p *DoubaoProvider) openConn(ctx context.Context) (*doubaoConn, error) {
	dev, err := p.loadDevice(ctx)
	if err != nil {
		return nil, err
	}
	rid := randUUID()
	wsURL := fmt.Sprintf("%s?aid=401734&device_id=%s", p.WSURL, url.QueryEscape(dev.DID))
	hdr := http.Header{}
	hdr.Set("User-Agent", dev.Phone.ua())
	hdr.Set("proto-version", "v2")
	hdr.Set("x-custom-keepalive", "true")
	conn, err := dialWS(ctx, wsURL, hdr, nil)
	if err != nil {
		p.resetDevice()
		return nil, err
	}
	appKey := p.appKey()
	if err := conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest(appKey, "StartTask", "", nil, rid, 0)); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "start failed")
		p.resetDevice()
		return nil, err
	}
	if err := doubaoExpectEvent(ctx, conn, "TaskStarted"); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "start failed")
		p.resetDevice()
		return nil, err
	}
	sessionJSON, _ := json.Marshal(map[string]any{
		"audio_info":              map[string]any{"channel": 1, "format": "speech_opus", "sample_rate": 16000},
		"enable_punctuation":      true,
		"enable_speech_rejection": p.EnableSpeechRejection,
		"extra": map[string]any{
			"app_name":             "oime",
			"cell_compress_rate":   8,
			"did":                  dev.DID,
			"enable_asr_threepass": p.EnableASRThreePass,
			"enable_asr_twopass":   true,
			"input_mode":           "stream",
		},
	})
	if err := conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest(appKey, "StartSession", string(sessionJSON), nil, rid, 0)); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "start session failed")
		p.resetDevice()
		return nil, err
	}
	if err := doubaoExpectEvent(ctx, conn, "SessionStarted"); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "start session failed")
		p.resetDevice()
		return nil, err
	}
	return &doubaoConn{conn: conn, rid: rid}, nil
}

func doubaoExpectEvent(ctx context.Context, conn *websocket.Conn, want string) error {
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		_, data, err := conn.Read(waitCtx)
		if err != nil {
			return err
		}
		r, err := doubaoParseResponse(data)
		if err != nil {
			return err
		}
		if strings.HasSuffix(r.Event, "Failed") || (r.Event == want && r.Status != doubaoOKStatus) {
			return fmt.Errorf("doubao %s %d: %s", r.Event, r.Status, r.Message)
		}
		if r.Event == want {
			return nil
		}
	}
}

func (p *DoubaoProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	dc, err := p.openConn(ctx)
	if err != nil {
		return nil, err
	}
	s := &doubaoSession{
		p:         p,
		sessionID: sessionID,
		onEvent:   onEvent,
		start:     time.Now(),
		ts0:       nowMS(),
		dc:        dc,
		tr:        newDoubaoTranscript(),
		recvDone:  make(chan error, 1),
	}
	go s.readLoop(dc.conn, dc.rid)
	return s, nil
}

type doubaoSession struct {
	p         *DoubaoProvider
	sessionID string
	onEvent   func(vktypes.TranscriptEvent)
	start     time.Time
	ts0       int64

	mu       sync.Mutex
	dc       *doubaoConn
	tr       *doubaoTranscript
	kept     [][]byte
	index    uint64
	closed   bool
	recvDone chan error
}

func (s *doubaoSession) readLoop(conn *websocket.Conn, _ string) {
	for {
		_, data, err := conn.Read(context.Background())
		if err != nil {
			s.recvDone <- err
			return
		}
		r, err := doubaoParseResponse(data)
		if err != nil {
			s.recvDone <- err
			return
		}
		if r.Result != "" {
			s.mu.Lock()
			text, ok := s.tr.update(r.Result)
			s.mu.Unlock()
			if ok && text != "" {
				emitEvent(s.onEvent, "doubao", s.sessionID, vktypes.EventPartial, text, "", 0, false, s.start)
			}
		}
		if strings.HasSuffix(r.Event, "Failed") {
			s.recvDone <- fmt.Errorf("doubao %s %d: %s", r.Event, r.Status, r.Message)
			return
		}
		if r.Event == "SessionFinished" {
			s.recvDone <- nil
			return
		}
	}
}

func (s *doubaoSession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	pkt := make([]byte, len(frame.RawBytes))
	copy(pkt, frame.RawBytes)
	s.kept = append(s.kept, pkt)
	kind := uint64(doubaoFrameMiddle)
	if s.index == 0 {
		kind = doubaoFrameFirst
	}
	meta := fmt.Sprintf(`{"extra":{},"timestamp_ms":%d}`, s.ts0+int64(s.index)*20)
	s.index++
	dc := s.dc
	s.mu.Unlock()

	if len(pkt) == 0 {
		return nil
	}
	return dc.conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest("", "TaskRequest", meta, pkt, dc.rid, kind))
}

func (s *doubaoSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	dc := s.dc
	idx := s.index
	kept := append([][]byte(nil), s.kept...)
	s.mu.Unlock()

	meta := fmt.Sprintf(`{"extra":{},"timestamp_ms":%d}`, s.ts0+int64(idx)*20)
	_ = dc.conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest("", "TaskRequest", meta, nil, dc.rid, doubaoFrameLast))
	_ = dc.conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest(s.p.appKey(), "FinishSession", "", nil, dc.rid, 0))

	limit := time.Duration(float64(time.Second) * (10.0 + float64(idx)/200.0))
	var outcome error
	select {
	case outcome = <-s.recvDone:
	case <-time.After(limit):
		outcome = errors.New("doubao finalize timeout")
	case <-ctx.Done():
		outcome = ctx.Err()
	}
	_ = dc.conn.Close(websocket.StatusNormalClosure, "")

	s.mu.Lock()
	text := s.tr.result()
	s.mu.Unlock()

	// Replay at 4x speed (5ms/frame) with a fresh device if rejected with empty text.
	if outcome != nil && text == "" && strings.Contains(outcome.Error(), "Failed") {
		s.p.resetDevice()
		replayed, rerr := s.replay(ctx, kept)
		if rerr != nil {
			s.p.resetDevice()
			errMsg := fmt.Sprintf("%s; replay failed: %s", outcome.Error(), rerr.Error())
			emitEvent(s.onEvent, "doubao", s.sessionID, vktypes.EventError, "", errMsg, 0, true, s.start)
			return errors.New(errMsg)
		}
		emitEvent(s.onEvent, "doubao", s.sessionID, vktypes.EventFinal, replayed, "", 0, false, s.start)
		return nil
	}
	if outcome != nil && text == "" {
		emitEvent(s.onEvent, "doubao", s.sessionID, vktypes.EventError, "", outcome.Error(), 0, true, s.start)
		return outcome
	}
	emitEvent(s.onEvent, "doubao", s.sessionID, vktypes.EventFinal, text, "", 0, false, s.start)
	return nil
}

func (s *doubaoSession) replay(ctx context.Context, frames [][]byte) (string, error) {
	dc, err := s.p.openConn(ctx)
	if err != nil {
		return "", err
	}
	defer dc.conn.Close(websocket.StatusNormalClosure, "")

	tr := newDoubaoTranscript()
	done := make(chan error, 1)
	go func() {
		for {
			_, data, err := dc.conn.Read(context.Background())
			if err != nil {
				done <- err
				return
			}
			r, err := doubaoParseResponse(data)
			if err != nil {
				done <- err
				return
			}
			if r.Result != "" {
				if text, ok := tr.update(r.Result); ok && text != "" {
					emitEvent(s.onEvent, "doubao", s.sessionID, vktypes.EventPartial, text, "", 0, false, s.start)
				}
			}
			if strings.HasSuffix(r.Event, "Failed") {
				done <- fmt.Errorf("doubao %s %d: %s", r.Event, r.Status, r.Message)
				return
			}
			if r.Event == "SessionFinished" {
				done <- nil
				return
			}
		}
	}()

	ts0 := nowMS()
	for i, pkt := range frames {
		if len(pkt) == 0 {
			continue
		}
		kind := uint64(doubaoFrameMiddle)
		if i == 0 {
			kind = doubaoFrameFirst
		}
		meta := fmt.Sprintf(`{"extra":{},"timestamp_ms":%d}`, ts0+int64(i)*20)
		if err := dc.conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest("", "TaskRequest", meta, pkt, dc.rid, kind)); err != nil {
			return "", err
		}
		time.Sleep(doubaoReplayInterval)
	}
	meta := fmt.Sprintf(`{"extra":{},"timestamp_ms":%d}`, ts0+int64(len(frames))*20)
	_ = dc.conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest("", "TaskRequest", meta, nil, dc.rid, doubaoFrameLast))
	_ = dc.conn.Write(ctx, websocket.MessageBinary, doubaoEncodeRequest(s.p.appKey(), "FinishSession", "", nil, dc.rid, 0))

	limit := time.Duration(float64(time.Second) * (10.0 + float64(len(frames))/200.0))
	select {
	case err := <-done:
		text := tr.result()
		if err != nil && text == "" {
			return "", err
		}
		return text, nil
	case <-time.After(limit):
		if text := tr.result(); text != "" {
			return text, nil
		}
		return "", errors.New("doubao replay timeout")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *doubaoSession) Cancel() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	dc := s.dc
	s.mu.Unlock()
	return dc.conn.Close(websocket.StatusNormalClosure, "cancel")
}
