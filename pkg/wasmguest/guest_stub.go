//go:build !wasip1

package wasmguest

import (
	"encoding/base64"
	"errors"
)

const (
	WSStatusOK      = byte(0)
	WSStatusTimeout = byte(1)
	WSStatusClosed  = byte(2)
	WSStatusError   = byte(3)
	WSMsgTypeText   = byte(1)
	WSMsgTypeBinary = byte(2)
)

// Plugin is implemented by VoiceKey WASM guests.
type Plugin interface {
	ManifestJSON() string
	Init(cfgJSON string, auth string) int32
	Prewarm() int32
	VerifyAuth(auth string) int32
	SessionStart() int32
	AudioFrame(data []byte, flags uint32, finalRange uint32) int32
	SessionFinish() int32
	SessionCancel() int32
}

// HTTPRequest matches voicekey_host.vk_http_request input JSON.
type HTTPRequest struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	BodyB64   string            `json:"body_b64,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

// HTTPResponse matches voicekey_host.vk_http_request output JSON.
type HTTPResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	BodyB64 string            `json:"body_b64,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// WSConnectRequest matches voicekey_host.vk_ws_connect input JSON.
type WSConnectRequest struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

// WSConnectResponse matches voicekey_host.vk_ws_connect output JSON.
type WSConnectResponse struct {
	ConnID int64  `json:"conn_id"`
	Error  string `json:"error,omitempty"`
}

var errNotWASI = errors.New("wasmguest host calls require GOOS=wasip1 GOARCH=wasm")

func RegisterPlugin(_ Plugin) {}

func ReturnBytes(_ []byte) uint64 { return 0 }

func PackPtrLen(ptr, length uint32) uint64 {
	return (uint64(ptr) << 32) | uint64(length)
}

func UnpackPtrLen(v uint64) (uint32, uint32) {
	return uint32(v >> 32), uint32(v)
}

func ReadAndFree(_ uint64) []byte { return nil }

func HTTPDo(_ HTTPRequest) (HTTPResponse, error) {
	return HTTPResponse{}, errNotWASI
}

func EncodeBody(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func DecodeBody(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

func WSConnect(_ WSConnectRequest) (WSConnectResponse, error) {
	return WSConnectResponse{}, errNotWASI
}

func WSSend(_ int64, _ byte, _ []byte) int32 { return -1 }

func WSRecv(_ int64, _ uint32) (byte, byte, []byte) { return WSStatusError, 0, nil }

func WSClose(_ int64, _ uint32, _ string) int32 { return -1 }

func EmitPartial(_ string) {}

func EmitFinal(_ string) {}

func EmitError(_ uint32, _ string) {}

func GetConfig() string { return "{}" }

func GetAuth() string { return "" }

func KVGet(_ string) (string, bool) { return "", false }

func KVSet(_, _ string) int32 { return -1 }

func Log(_ uint32, _ string) {}
