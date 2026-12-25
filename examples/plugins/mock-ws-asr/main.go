package main

import (
	"encoding/json"

	"github.com/fumayulaa/voicekey-go/pkg/wasmguest"
)

type config struct {
	WSURL string `json:"ws_url"`
}

type wsMsg struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mockWSASR struct {
	cfg    config
	connID int64
	frames int
}

const manifestJSON = `{
  "id": "mock-ws-asr",
  "name": "Mock WebSocket ASR",
  "version": "1.0.0",
  "api": "v1",
  "kind": "asr",
  "description": "Reference Go WASI reactor streaming ASR plugin",
  "audio": { "codec": "pcm16", "sample_rate": 16000, "frame_ms": 20 },
  "auth": { "type": "none" },
  "net": { "allowed_hosts": ["127.0.0.1", "localhost"] }
}`

func (m *mockWSASR) ManifestJSON() string {
	return manifestJSON
}

func (m *mockWSASR) Init(cfgJSON string, _ string) int32 {
	if cfgJSON != "" {
		_ = json.Unmarshal([]byte(cfgJSON), &m.cfg)
	}
	wasmguest.Log(1, "mock-ws-asr initialized")
	return 0
}

func (m *mockWSASR) Prewarm() int32 {
	return 0
}

func (m *mockWSASR) VerifyAuth(_ string) int32 {
	return 0
}

func (m *mockWSASR) SessionStart() int32 {
	if m.cfg.WSURL == "" {
		wasmguest.EmitError(400, "missing ws_url config")
		return -1
	}
	resp, err := wasmguest.WSConnect(wasmguest.WSConnectRequest{
		URL:       m.cfg.WSURL,
		TimeoutMS: 5000,
	})
	if err != nil || resp.Error != "" || resp.ConnID <= 0 {
		msg := resp.Error
		if err != nil {
			msg = err.Error()
		}
		wasmguest.EmitError(502, "ws connect failed: "+msg)
		return -2
	}
	m.connID = resp.ConnID
	m.frames = 0
	startMsg := []byte(`{"type":"start"}`)
	wasmguest.WSSend(m.connID, wasmguest.WSMsgTypeText, startMsg)
	return 0
}

func (m *mockWSASR) AudioFrame(data []byte, _ uint32, _ uint32) int32 {
	if m.connID <= 0 {
		return 0
	}
	if len(data) > 0 {
		m.frames++
		if rc := wasmguest.WSSend(m.connID, wasmguest.WSMsgTypeBinary, data); rc != 0 {
			wasmguest.EmitError(500, "ws send audio failed")
			return rc
		}
	}
	// Drain any incoming messages (also called with len==0 on host wsNotify!).
	m.drainMessages(0)
	return 0
}

func (m *mockWSASR) drainMessages(timeoutMS uint32) bool {
	sawFinal := false
	for i := 0; i < 16; i++ {
		st, _, payload := wasmguest.WSRecv(m.connID, timeoutMS)
		if st == wasmguest.WSStatusTimeout {
			break
		}
		if st == wasmguest.WSStatusClosed || st == wasmguest.WSStatusError {
			return true
		}
		if st == wasmguest.WSStatusOK && len(payload) > 0 {
			var msg wsMsg
			if err := json.Unmarshal(payload, &msg); err == nil {
				switch msg.Type {
				case "partial":
					wasmguest.EmitPartial(msg.Text)
				case "final":
					wasmguest.EmitFinal(msg.Text)
					sawFinal = true
				case "error":
					wasmguest.EmitError(500, msg.Text)
				}
			}
		}
		timeoutMS = 0
	}
	return sawFinal
}

func (m *mockWSASR) SessionFinish() int32 {
	if m.connID <= 0 {
		return 0
	}
	wasmguest.WSSend(m.connID, wasmguest.WSMsgTypeText, []byte(`{"type":"finish"}`))
	for i := 0; i < 100; i++ {
		if m.drainMessages(10) {
			break
		}
	}
	wasmguest.WSClose(m.connID, 1000, "done")
	m.connID = 0
	return 0
}

func (m *mockWSASR) SessionCancel() int32 {
	if m.connID > 0 {
		wasmguest.WSClose(m.connID, 1000, "cancelled")
		m.connID = 0
	}
	return 0
}

func init() {
	wasmguest.RegisterPlugin(&mockWSASR{})
}

func main() {}
