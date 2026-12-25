package providers

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	baiduBaseURL       = "https://vse.baidu.com/v2"
	baiduVer           = "4.8.3.285"
	baiduPID           = 597
	baiduKey           = "com.baidu.input_nlu"
	baiduApp           = "com.baidu.input"
	baiduPackSize      = 8
	baiduCBRFrameBytes = 80
	baiduCacheFile     = "baidu.json"
)

func baiduPacket(typ byte, payload []byte) []byte {
	n := uint32(len(payload) + 1)
	out := make([]byte, 4+n)
	binary.LittleEndian.PutUint32(out[0:4], n)
	out[4] = typ
	copy(out[5:], payload)
	return out
}

func baiduStartPacket(sn, cuid string) ([]byte, error) {
	j := map[string]any{
		"key":                 baiduKey,
		"appid":               baiduPID,
		"pam":                 "",
		"vp_pam":              "",
		"wwd":                 "",
		"ctl":                 `{"s_wake":true,"s_sdk_vad_mode":1,"s_link_switch":"ws"}`,
		"cuid":                cuid,
		"sdk_vad_mode":        0,
		"pfm":                 "",
		"ver":                 baiduVer,
		"use_mapping":         0,
		"map_multi_info":      "",
		"pid":                 baiduPID,
		"smr":                 16000,
		"trig":                0,
		"enable_combined_tts": 1,
		"sn":                  sn,
		"lsn":                 sn,
		"rgn_id":              "",
		"app":                 baiduApp,
		"offline_auth_ctrl":   0,
		"cid":                 0,
		"prop_list":           []int{10005},
		"debug":               0,
		"msn":                 sn,
		"crt":                 0,
		"dep":                 `{"pkg":"com.apple.mobilenotes"}`,
		"cookie":              "",
		"masr":                0,
		"midx":                1,
		"fun":                 537198592,
	}
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return nil, err
	}
	var defl bytes.Buffer
	fw, err := flate.NewWriter(&defl, flate.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(raw); err != nil {
		return nil, err
	}
	if err := fw.Close(); err != nil {
		return nil, err
	}
	crc := crc32.ChecksumIEEE(raw)
	payload := make([]byte, 0, 10+defl.Len()+8)
	payload = append(payload, 'u', '{')
	payload = append(payload, 8, 0, 0, 0, 0, 0, 0, 3)
	payload = append(payload, defl.Bytes()...)
	var tail [8]byte
	binary.LittleEndian.PutUint32(tail[0:4], crc)
	binary.LittleEndian.PutUint32(tail[4:8], uint32(len(raw)))
	payload = append(payload, tail[:]...)
	return baiduPacket(0, payload), nil
}

func baiduEncodeFrame(opusData []byte, finalRange uint32) []byte {
	out := make([]byte, 8+len(opusData))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(opusData)))
	binary.BigEndian.PutUint32(out[4:8], finalRange)
	copy(out[8:], opusData)
	return out
}

type baiduDev struct {
	CUID string `json:"cuid"`
}

func loadBaiduCUID(dataDir string) string {
	var d baiduDev
	if err := settings.LoadCache(dataDir, baiduCacheFile, &d); err == nil && d.CUID != "" {
		return d.CUID
	}
	d.CUID = strings.ToUpper(randUUIDSimple()) + "|" + strings.ToUpper(randLower(9))
	_ = settings.SaveCache(dataDir, baiduCacheFile, d)
	return d.CUID
}

func baiduHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = false
	return &http.Client{Transport: tr}
}

// BaiduProvider implements Baidu IME dual HTTP/1.1 chunked /v2/down + /v2/up ASR.
type BaiduProvider struct {
	DataDir     string
	BaseURL     string
	HTTPClient  *http.Client
	UpTimeout   time.Duration
	DownTimeout time.Duration
}

func NewBaiduProvider(dataDir string) *BaiduProvider {
	return &BaiduProvider{
		DataDir:     dataDir,
		BaseURL:     baiduBaseURL,
		HTTPClient:  baiduHTTPClient(),
		UpTimeout:   12 * time.Second,
		DownTimeout: 8 * time.Second,
	}
}

func (p *BaiduProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "baidu",
		Name:    "百度输入法",
		Version: "1.0.1",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:          vktypes.CodecOpus,
			SampleRate:     16000,
			FrameMS:        20,
			OpusApp:        vktypes.OpusAppAudio,
			Bitrate:        32000,
			VBR:            false,
			NeedFinalRange: true,
		},
		Auth: vktypes.AuthSpec{Type: "none"},
		Net:  vktypes.NetSpec{AllowedHosts: []string{"vse.baidu.com"}},
	}
}

func (p *BaiduProvider) Init(cfg map[string]any, _ string) error {
	if v := cfgString(cfg, "base_url"); v != "" {
		p.BaseURL = strings.TrimRight(v, "/")
	}
	return nil
}

func (p *BaiduProvider) Prewarm(_ context.Context) error              { return nil }
func (p *BaiduProvider) VerifyAuth(_ context.Context, _ string) error { return nil }
func (p *BaiduProvider) Close() error                                 { return nil }

func (p *BaiduProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	sn := randUUID()
	cuid := loadBaiduCUID(p.DataDir)
	startPkt, err := baiduStartPacket(sn, cuid)
	if err != nil {
		return nil, err
	}
	hc := p.HTTPClient
	if hc == nil {
		hc = baiduHTTPClient()
	}

	pr, pw := io.Pipe()
	s := &baiduSession{
		p:         p,
		sessionID: sessionID,
		onEvent:   onEvent,
		start:     time.Now(),
		pw:        pw,
		first:     true,
		upDone:    make(chan error, 1),
		downDone:  make(chan error, 1),
	}

	downReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/down?sn="+sn, nil)
	if err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return nil, err
	}
	downReq.Header.Set("Content-Type", "text/json")
	downReq.Header.Set("Accept-Encoding", "identity")

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/up?sn="+sn, pr)
	if err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return nil, err
	}
	upReq.Header.Set("Content-Type", "application/octet-stream")

	go func() {
		resp, err := hc.Do(upReq)
		if err != nil {
			_ = pr.CloseWithError(err)
			s.upDone <- err
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			uerr := fmt.Errorf("baidu up HTTP %d", resp.StatusCode)
			_ = pr.CloseWithError(uerr)
			s.upDone <- uerr
			return
		}
		s.upDone <- nil
	}()

	go func() {
		resp, err := hc.Do(downReq)
		if err != nil {
			s.downDone <- err
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			s.downDone <- fmt.Errorf("baidu down HTTP %d", resp.StatusCode)
			return
		}
		var buf []byte
		tmp := make([]byte, 4096)
		for {
			n, rerr := resp.Body.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
				for len(buf) >= 4 {
					frameLen := int(binary.LittleEndian.Uint32(buf[0:4]))
					if frameLen <= 0 || frameLen > 1_000_000 || len(buf) < 4+frameLen {
						break
					}
					typ := buf[4]
					body := make([]byte, frameLen-1)
					copy(body, buf[5:4+frameLen])
					buf = buf[4+frameLen:]
					if s.onFrame(typ, body) {
						s.downDone <- nil
						return
					}
				}
			}
			if rerr != nil {
				if rerr == io.EOF {
					s.mu.Lock()
					ok := s.terminalOK || s.errMsg != ""
					s.mu.Unlock()
					if !ok {
						s.downDone <- errors.New("baidu down stream EOF before terminal frame")
					} else {
						s.downDone <- nil
					}
				} else {
					s.downDone <- rerr
				}
				return
			}
		}
	}()

	if _, err := pw.Write(startPkt); err != nil {
		_ = pw.Close()
		return nil, err
	}
	_, _ = pw.Write(baiduPacket(5, []byte(`{"realtime-log":"INPUT&a1&13.3.16.2&0&com.baidu.input"}`)))
	return s, nil
}

type baiduSession struct {
	p         *BaiduProvider
	sessionID string
	onEvent   func(vktypes.TranscriptEvent)
	start     time.Time

	mu         sync.Mutex
	pw         *io.PipeWriter
	batch      []byte
	count      int
	first      bool
	text       string
	errMsg     string
	done       bool
	terminalOK bool
	closed     bool
	upDone     chan error
	downDone   chan error
}

func (s *baiduSession) onFrame(typ byte, body []byte) bool {
	if typ == 244 || typ == 243 || len(body) == 0 {
		if typ == 243 {
			s.mu.Lock()
			s.done = true
			s.terminalOK = s.errMsg == ""
			s.mu.Unlock()
			return true
		}
		return false
	}
	var v struct {
		ErrNo      int64  `json:"err_no"`
		ErrMsg     string `json:"err_msg"`
		ResultType string `json:"result_type"`
		Result     struct {
			Word []string `json:"word"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return false
	}
	var emitText string
	s.mu.Lock()
	if len(v.Result.Word) > 0 && v.Result.Word[0] != s.text {
		s.text = v.Result.Word[0]
		emitText = s.text
	}
	if v.ErrNo != 0 {
		if v.ErrMsg != "" {
			s.errMsg = v.ErrMsg
		} else {
			s.errMsg = fmt.Sprintf("err_no=%d", v.ErrNo)
		}
		s.done = true
		s.terminalOK = false
	} else if v.ResultType == "TS_RESULT_TYPE_ONEBSET" {
		s.done = true
		s.terminalOK = true
	}
	done := s.done
	s.mu.Unlock()
	if emitText != "" {
		emitEvent(s.onEvent, "baidu", s.sessionID, vktypes.EventPartial, emitText, "", 0, false, s.start)
	}
	return done
}

func (s *baiduSession) PushFrame(_ context.Context, frame vktypes.EncodedFrame) error {
	if len(frame.RawBytes) != baiduCBRFrameBytes || frame.FinalRange == 0 {
		return fmt.Errorf("baidu invalid CBR Opus frame: len=%d final_range=%d (want len=%d and non-zero final_range)",
			len(frame.RawBytes), frame.FinalRange, baiduCBRFrameBytes)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.batch = append(s.batch, baiduEncodeFrame(frame.RawBytes, frame.FinalRange)...)
	s.count++
	if s.count >= baiduPackSize {
		payload := make([]byte, 0, 4+len(s.batch))
		if s.first {
			s.first = false
			payload = append(payload, 0x44, 0, 0, 0)
		}
		payload = append(payload, s.batch...)
		s.batch = s.batch[:0]
		s.count = 0
		_, err := s.pw.Write(baiduPacket(1, payload))
		return err
	}
	return nil
}

func (s *baiduSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if len(s.batch) > 0 {
		payload := make([]byte, 0, 4+len(s.batch))
		if s.first {
			s.first = false
			payload = append(payload, 0x44, 0, 0, 0)
		}
		payload = append(payload, s.batch...)
		s.batch = nil
		_, _ = s.pw.Write(baiduPacket(1, payload))
	}
	_, _ = s.pw.Write(baiduPacket(9, nil))
	_, _ = s.pw.Write(baiduPacket(7, nil))
	_ = s.pw.Close()
	s.mu.Unlock()

	upTimeout := s.p.UpTimeout
	if upTimeout <= 0 {
		upTimeout = 12 * time.Second
	}
	downTimeout := s.p.DownTimeout
	if downTimeout <= 0 {
		downTimeout = 8 * time.Second
	}

	var upErr, downErr error
	select {
	case upErr = <-s.upDone:
	case <-time.After(upTimeout):
		upErr = errors.New("baidu upstream timeout")
	case <-ctx.Done():
		upErr = ctx.Err()
	}

	select {
	case downErr = <-s.downDone:
	case <-time.After(downTimeout):
		downErr = errors.New("baidu downstream timeout")
	case <-ctx.Done():
		if downErr == nil {
			downErr = ctx.Err()
		}
	}

	s.mu.Lock()
	text := s.text
	errMsg := s.errMsg
	terminalOK := s.terminalOK
	s.mu.Unlock()

	var finalErr error
	switch {
	case errMsg != "":
		finalErr = errors.New("baidu " + errMsg)
	case downErr != nil:
		finalErr = downErr
	case upErr != nil:
		finalErr = upErr
	case !terminalOK:
		finalErr = errors.New("baidu stream finished without verified terminal state")
	}

	if finalErr != nil {
		emitEvent(s.onEvent, "baidu", s.sessionID, vktypes.EventError, "", finalErr.Error(), 0, true, s.start)
		return finalErr
	}
	emitEvent(s.onEvent, "baidu", s.sessionID, vktypes.EventFinal, text, "", 0, false, s.start)
	return nil
}

func (s *baiduSession) Cancel() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.batch = nil
	pw := s.pw
	s.mu.Unlock()
	return pw.CloseWithError(errors.New("cancelled"))
}
