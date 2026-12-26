package providers

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

const (
	sogouURL       = "https://ltalk.speech.sogou.com/index.lt"
	sogouPackSize  = 10
	sogouTypeNo    = 20512
	sogouVer       = 1258
	sogouPkg       = "com.sogou.sogouinput"
	sogouCacheFile = "sogou.json"
)

type sogouDev struct {
	IMEI string `json:"imei"`
}

func loadSogouIMEI(dataDir string) string {
	var d sogouDev
	if err := settings.LoadCache(dataDir, sogouCacheFile, &d); err == nil && d.IMEI != "" {
		return d.IMEI
	}
	d.IMEI = strings.ToUpper(randUUID())
	_ = settings.SaveCache(dataDir, sogouCacheFile, d)
	return d.IMEI
}

func sogouWrap(opusData []byte) []byte {
	out := make([]byte, 8+len(opusData))
	copy(out[0:4], "opus")
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(opusData)))
	copy(out[8:], opusData)
	return out
}

// SogouProvider implements Sogou IME HTTP POST Opus ASR.
type SogouProvider struct {
	DataDir    string
	Endpoint   string
	HTTPClient *http.Client
}

func NewSogouProvider(dataDir string) *SogouProvider {
	return &SogouProvider{
		DataDir:    dataDir,
		Endpoint:   sogouURL,
		HTTPClient: sharedWSHTTPClient,
	}
}

func (p *SogouProvider) Manifest() vktypes.PluginManifest {
	return vktypes.PluginManifest{
		ID:      "sogou",
		Name:    "搜狗输入法",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "cloud",
		Builtin: true,
		Audio: vktypes.AudioSpec{
			Codec:      vktypes.CodecOpus,
			SampleRate: 16000,
			FrameMS:       20,
			LeadSilenceMS: 200,
			OpusApp:    vktypes.OpusAppAudio,
			Bitrate:    16000,
			Complexity: 5,
		},
		Auth: vktypes.AuthSpec{Type: "none"},
		Net:  vktypes.NetSpec{AllowedHosts: []string{"ltalk.speech.sogou.com"}},
	}
}

func (p *SogouProvider) Init(cfg map[string]any, _ string) error {
	if v := cfgString(cfg, "endpoint"); v != "" {
		p.Endpoint = v
	}
	return nil
}

func (p *SogouProvider) Prewarm(ctx context.Context) error {
	ep := p.Endpoint
	if ep == "" {
		ep = sogouURL
	}
	return warmOrigin(ctx, ep)
}
func (p *SogouProvider) VerifyAuth(_ context.Context, _ string) error { return nil }
func (p *SogouProvider) Close() error                             { return nil }

func (p *SogouProvider) post(ctx context.Context, imei string, startMS int64, seq uint64, blob []byte) (string, int64, string, error) {
	url := fmt.Sprintf(
		"%s?area=0&base_no=&cancel=0&imei_no=%s&start_time=%d&sequence_no=%d&voice_length=%d&result_amount=5&type_no=%d&v=%d&package_name=%s&action_type=0&input_type=0&partial=1&token=0&net_type=wifi&action_time=%d&entry_type=0&contactkey=%%7C%%7C%s%%7C%%7C&chuosign=0&audio_type=1",
		p.Endpoint, imei, startMS, seq, len(blob), sogouTypeNo, sogouVer, sogouPkg, nowMS(), imei,
	)
	body := make([]byte, 0, len("voice_content=")+len(blob))
	body = append(body, "voice_content="...)
	body = append(body, blob...)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", 0, "", err
	}
	hc := p.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", 0, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", 0, "", err
	}
	var v struct {
		Status  int64  `json:"status"`
		Message string `json:"message"`
		Result  []struct {
			VS []struct {
				S string `json:"s"`
			} `json:"vs"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", 0, "", err
	}
	word := ""
	if len(v.Result) > 0 && len(v.Result[0].VS) > 0 {
		word = v.Result[0].VS[0].S
	}
	return word, v.Status, v.Message, nil
}

func (p *SogouProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	sessCtx, sessCancel := context.WithCancel(ctx)
	return &sogouSession{
		p:          p,
		sessionID:  sessionID,
		onEvent:    onEvent,
		imei:       loadSogouIMEI(p.DataDir),
		startMS:    nowMS(),
		start:      time.Now(),
		sessCtx:    sessCtx,
		sessCancel: sessCancel,
	}, nil
}

type sogouSession struct {
	p          *SogouProvider
	sessionID  string
	onEvent    func(vktypes.TranscriptEvent)
	imei       string
	startMS    int64
	start      time.Time
	sessCtx    context.Context
	sessCancel context.CancelFunc

	ioMu   sync.Mutex
	mu     sync.Mutex
	batch  []byte
	count  int
	seq    uint64
	text   string
	closed bool
}

func (s *sogouSession) PushFrame(ctx context.Context, frame vktypes.EncodedFrame) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.batch = append(s.batch, sogouWrap(frame.RawBytes)...)
	s.count++
	if s.count < sogouPackSize {
		s.mu.Unlock()
		return nil
	}
	blob := make([]byte, len(s.batch))
	copy(blob, s.batch)
	s.batch = s.batch[:0]
	s.count = 0
	seq := s.seq
	s.seq++
	s.mu.Unlock()

	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	reqCtx := ctx
	if s.sessCtx != nil {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithCancel(ctx)
		stop := context.AfterFunc(s.sessCtx, cancel)
		defer func() {
			stop()
			cancel()
		}()
	}
	word, status, msg, err := s.p.post(reqCtx, s.imei, s.startMS, seq, blob)
	if err != nil {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if !closed {
			emitEvent(s.onEvent, "sogou", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
		}
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	changed := word != "" && word != s.text
	if changed {
		s.text = word
	}
	curText := s.text
	s.mu.Unlock()

	if changed {
		emitEvent(s.onEvent, "sogou", s.sessionID, vktypes.EventPartial, word, "", 0, false, s.start)
	}
	if status < 0 && curText == "" {
		if msg == "" {
			msg = "识别失败"
		}
		err := fmt.Errorf("sogou %s", msg)
		emitEvent(s.onEvent, "sogou", s.sessionID, vktypes.EventError, "", err.Error(), int(status), true, s.start)
		return err
	}
	return nil
}

func (s *sogouSession) Finish(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	blob := make([]byte, len(s.batch))
	copy(blob, s.batch)
	s.batch = nil
	seq := s.seq
	s.mu.Unlock()

	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	if len(blob) > 0 {
		word, status, msg, err := s.p.post(ctx, s.imei, s.startMS, seq, blob)
		s.mu.Lock()
		if err != nil {
			cur := s.text
			s.mu.Unlock()
			if cur == "" {
				emitEvent(s.onEvent, "sogou", s.sessionID, vktypes.EventError, "", err.Error(), 0, true, s.start)
				return err
			}
		} else {
			if word != "" {
				s.text = word
			}
			cur := s.text
			s.mu.Unlock()
			if status < 0 && cur == "" {
				if msg == "" {
					msg = "识别失败"
				}
				err := fmt.Errorf("sogou %s", msg)
				emitEvent(s.onEvent, "sogou", s.sessionID, vktypes.EventError, "", err.Error(), int(status), true, s.start)
				return err
			}
		}
	}
	s.mu.Lock()
	finalText := s.text
	s.mu.Unlock()
	emitEvent(s.onEvent, "sogou", s.sessionID, vktypes.EventFinal, finalText, "", 0, false, s.start)
	return nil
}

func (s *sogouSession) Cancel() error {
	s.mu.Lock()
	s.closed = true
	s.batch = nil
	cancel := s.sessCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}
