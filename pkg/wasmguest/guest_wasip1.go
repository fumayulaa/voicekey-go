//go:build wasip1

package wasmguest

import (
	"encoding/base64"
	"encoding/json"
	"unsafe"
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

//go:wasmimport voicekey_host vk_http_request
func hostHTTPRequest(reqPtr, reqLen uint32) uint64

//go:wasmimport voicekey_host vk_ws_connect
func hostWSConnect(reqPtr, reqLen uint32) uint64

//go:wasmimport voicekey_host vk_ws_send
func hostWSSend(connID int64, msgType, ptr, length uint32) int32

//go:wasmimport voicekey_host vk_ws_recv
func hostWSRecv(connID int64, timeoutMS uint32) uint64

//go:wasmimport voicekey_host vk_ws_close
func hostWSClose(connID int64, code, reasonPtr, reasonLen uint32) int32

//go:wasmimport voicekey_host vk_emit_partial
func hostEmitPartial(ptr, length uint32)

//go:wasmimport voicekey_host vk_emit_final
func hostEmitFinal(ptr, length uint32)

//go:wasmimport voicekey_host vk_emit_error
func hostEmitError(code, ptr, length uint32)

//go:wasmimport voicekey_host vk_get_config
func hostGetConfig() uint64

//go:wasmimport voicekey_host vk_get_auth
func hostGetAuth() uint64

//go:wasmimport voicekey_host vk_kv_get
func hostKVGet(kPtr, kLen uint32) uint64

//go:wasmimport voicekey_host vk_kv_set
func hostKVSet(kPtr, kLen, vPtr, vLen uint32) int32

//go:wasmimport voicekey_host vk_log
func hostLog(level, ptr, length uint32)

var (
	pinned         = make(map[uint32][]byte)
	activePlugin   Plugin
)

// RegisterPlugin binds a Plugin implementation to the ABI v1 WASM exports.
func RegisterPlugin(p Plugin) {
	activePlugin = p
}

//go:wasmexport vk_alloc
func vkAlloc(size uint32) uint32 {
	if size == 0 {
		return 0
	}
	buf := make([]byte, size)
	ptr := uint32(uintptr(unsafe.Pointer(&buf[0])))
	pinned[ptr] = buf
	return ptr
}

//go:wasmexport vk_dealloc
func vkDealloc(ptr uint32, _ uint32) {
	delete(pinned, ptr)
}

//go:wasmexport vk_manifest
func vkManifest() uint64 {
	if activePlugin == nil {
		return 0
	}
	return ReturnBytes([]byte(activePlugin.ManifestJSON()))
}

//go:wasmexport vk_init
func vkInit() int32 {
	if activePlugin == nil {
		return -1
	}
	return activePlugin.Init(GetConfig(), GetAuth())
}

//go:wasmexport vk_prewarm
func vkPrewarm() int32 {
	if activePlugin == nil {
		return 0
	}
	return activePlugin.Prewarm()
}

//go:wasmexport vk_verify_auth
func vkVerifyAuth() int32 {
	if activePlugin == nil {
		return 0
	}
	return activePlugin.VerifyAuth(GetAuth())
}

//go:wasmexport vk_session_start
func vkSessionStart() int32 {
	if activePlugin == nil {
		return -1
	}
	return activePlugin.SessionStart()
}

//go:wasmexport vk_audio_frame
func vkAudioFrame(ptr, length, flags, finalRange uint32) int32 {
	if activePlugin == nil {
		return -1
	}
	var data []byte
	if ptr != 0 && length > 0 {
		src := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
		data = make([]byte, length)
		copy(data, src)
	}
	return activePlugin.AudioFrame(data, flags, finalRange)
}

//go:wasmexport vk_session_finish
func vkSessionFinish() int32 {
	if activePlugin == nil {
		return 0
	}
	return activePlugin.SessionFinish()
}

//go:wasmexport vk_session_cancel
func vkSessionCancel() int32 {
	if activePlugin == nil {
		return 0
	}
	return activePlugin.SessionCancel()
}

// ReturnBytes allocates and pins a copy of b for returning (ptr<<32 | len) to the host.
func ReturnBytes(b []byte) uint64 {
	if len(b) == 0 {
		return 0
	}
	ptr := vkAlloc(uint32(len(b)))
	dst := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(b))
	copy(dst, b)
	return PackPtrLen(ptr, uint32(len(b)))
}

// PackPtrLen packs a 32-bit pointer and length into a 64-bit ABI value.
func PackPtrLen(ptr, length uint32) uint64 {
	return (uint64(ptr) << 32) | uint64(length)
}

// UnpackPtrLen unpacks a 64-bit ABI value into pointer and length.
func UnpackPtrLen(v uint64) (uint32, uint32) {
	return uint32(v >> 32), uint32(v)
}

// ReadAndFree copies bytes from a packed (ptr, len) and frees the guest allocation.
func ReadAndFree(packed uint64) []byte {
	ptr, length := UnpackPtrLen(packed)
	if ptr == 0 || length == 0 {
		return nil
	}
	src := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
	out := make([]byte, length)
	copy(out, src)
	vkDealloc(ptr, length)
	return out
}

func bytesPtrLen(b []byte) (uint32, uint32) {
	if len(b) == 0 {
		return 0, 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0]))), uint32(len(b))
}

// HTTPDo executes an allowlisted HTTP request via the host.
func HTTPDo(req HTTPRequest) (HTTPResponse, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return HTTPResponse{}, err
	}
	p, l := bytesPtrLen(b)
	raw := ReadAndFree(hostHTTPRequest(p, l))
	var resp HTTPResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return HTTPResponse{}, err
	}
	return resp, nil
}

// EncodeBody encodes raw bytes to base64 for HTTPRequest.BodyB64.
func EncodeBody(b []byte) string {
	return base64.StdEncoding.EncodeToString(b)
}

// DecodeBody decodes base64 from HTTPResponse.BodyB64.
func DecodeBody(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(s)
}

// WSConnect opens an allowlisted WebSocket via the host.
func WSConnect(req WSConnectRequest) (WSConnectResponse, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return WSConnectResponse{}, err
	}
	p, l := bytesPtrLen(b)
	raw := ReadAndFree(hostWSConnect(p, l))
	var resp WSConnectResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return WSConnectResponse{}, err
	}
	return resp, nil
}

// WSSend sends a text or binary WebSocket message.
func WSSend(connID int64, msgType byte, payload []byte) int32 {
	p, l := bytesPtrLen(payload)
	return hostWSSend(connID, uint32(msgType), p, l)
}

// WSRecv polls for a WebSocket message and returns (status, msgType, payload).
func WSRecv(connID int64, timeoutMS uint32) (byte, byte, []byte) {
	raw := ReadAndFree(hostWSRecv(connID, timeoutMS))
	if len(raw) < 2 {
		return WSStatusError, 0, nil
	}
	return raw[0], raw[1], raw[2:]
}

// WSClose closes a WebSocket connection.
func WSClose(connID int64, code uint32, reason string) int32 {
	b := []byte(reason)
	p, l := bytesPtrLen(b)
	return hostWSClose(connID, code, p, l)
}

// EmitPartial emits a partial transcript.
func EmitPartial(text string) {
	b := []byte(text)
	p, l := bytesPtrLen(b)
	hostEmitPartial(p, l)
}

// EmitFinal emits a final transcript.
func EmitFinal(text string) {
	b := []byte(text)
	p, l := bytesPtrLen(b)
	hostEmitFinal(p, l)
}

// EmitError emits an error (401/403 maps to auth_expired on the host).
func EmitError(code uint32, msg string) {
	b := []byte(msg)
	p, l := bytesPtrLen(b)
	hostEmitError(code, p, l)
}

// GetConfig reads plugin configuration JSON from the host.
func GetConfig() string {
	b := ReadAndFree(hostGetConfig())
	return string(b)
}

// GetAuth reads plugin auth token/cookies from the host.
func GetAuth() string {
	b := ReadAndFree(hostGetAuth())
	return string(b)
}

// KVGet reads a key from persistent per-plugin KV storage.
func KVGet(key string) (string, bool) {
	kb := []byte(key)
	kp, kl := bytesPtrLen(kb)
	raw := ReadAndFree(hostKVGet(kp, kl))
	if raw == nil {
		return "", false
	}
	return string(raw), true
}

// KVSet writes a key/value to persistent per-plugin KV storage.
func KVSet(key, val string) int32 {
	kb := []byte(key)
	vb := []byte(val)
	kp, kl := bytesPtrLen(kb)
	vp, vl := bytesPtrLen(vb)
	return hostKVSet(kp, kl, vp, vl)
}

// Log writes a structured log message to the host plugin JSONL log.
func Log(level uint32, msg string) {
	b := []byte(msg)
	p, l := bytesPtrLen(b)
	hostLog(level, p, l)
}
