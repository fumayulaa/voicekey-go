package ipc

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
)

const (
	MethodSessionToggle         = "session.toggle"
	MethodSessionStart          = "session.start"
	MethodSessionStop           = "session.stop"
	MethodSessionStatus         = "session.status"
	MethodSessionSetChannel     = "session.set_channel"
	MethodSessionSimHot         = "session.sim_hot"
	MethodSessionPick           = "session.pick"
	MethodSessionTestWAV        = "session.test_wav"
	MethodSessionCommitPending  = "session.commit_pending"
	MethodSessionDismissPending = "session.dismiss_pending"
	MethodPluginReload          = "plugin.reload"
	MethodPluginHotReload       = "plugin.hot_reload"
	MethodPluginInstallDeeplink = "plugin.install_deeplink"
	MethodMicList               = "mic.list"
	MethodSettingsSetMic        = "settings.set_mic"
	MethodStatsSummary          = "stats.summary"
	MethodHistoryList           = "history.list"
	MethodHistoryClear          = "history.clear"
	MethodDaemonQuit            = "daemon.quit"
	MethodDaemonRestart         = "daemon.restart"
)

// StatsSummaryParams queries aggregated dictation statistics for a period ("today", "7d", "30d", "all").
type StatsSummaryParams struct {
	Period string `json:"period,omitempty"`
}

// HistoryListParams queries recent utterance history entries.
type HistoryListParams struct {
	Limit int `json:"limit,omitempty"`
}

// HistoryClearParams clears utterance history (and optionally all aggregated stats).
type HistoryClearParams struct {
	ClearStats bool `json:"clear_stats,omitempty"`
}

// SetMicParams configures preferred microphone by ID, display name, or 'default'.
type SetMicParams struct {
	Mic string `json:"mic"`
}

// SetChannelParams configures active channel (and optional multi list) via IPC.
type SetChannelParams struct {
	Channel string   `json:"channel"`
	Multi   []string `json:"multi,omitempty"`
}

// SimHotParams triggers hotkey events via IPC without touching physical keyboard focus.
type SimHotParams struct {
	Action string `json:"action"` // "tap", "hold", "cancel", "escape"
	HoldMS int    `json:"hold_ms,omitempty"`
}

// PickParams drives candidate navigation/selection via IPC.
type PickParams struct {
	Key string `json:"key"` // "1".."9", "tab", "up", "down", "enter", "esc"
}

// TestWAVParams runs an end-to-end streaming recognition test on a 16kHz mono WAV file.
type TestWAVParams struct {
	WAVPath string `json:"wav_path"`
	Channel string `json:"channel,omitempty"`
	Fast    bool   `json:"fast,omitempty"`
}

// Request represents a JSON-RPC 2.0 request.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response represents a JSON-RPC 2.0 response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError represents a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// DeepLinkSpec holds a validated voicekey://plugin/add?... deeplink.
type DeepLinkSpec struct {
	Repo   string `json:"repo"`
	Ref    string `json:"ref"`
	SHA256 string `json:"sha256"`
}

// ParseDeepLink validates voicekey://plugin/add?repo=...&ref=...&sha256=...
func ParseDeepLink(rawURL string) (DeepLinkSpec, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return DeepLinkSpec{}, fmt.Errorf("invalid deeplink url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "voicekey") || !strings.EqualFold(u.Host, "plugin") || strings.Trim(u.Path, "/") != "add" {
		return DeepLinkSpec{}, errors.New("deeplink must match voicekey://plugin/add?repo=...&ref=...&sha256=...")
	}
	q := u.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	sha := strings.ToLower(strings.TrimSpace(q.Get("sha256")))
	if repo == "" || !strings.Contains(repo, "/") {
		return DeepLinkSpec{}, errors.New("deeplink missing valid repo (owner/name)")
	}
	if strings.Contains(repo, "..") || strings.Contains(repo, "\\") {
		return DeepLinkSpec{}, errors.New("deeplink repo contains forbidden characters")
	}
	if ref == "" {
		ref = "main"
	}
	if len(sha) != 64 {
		return DeepLinkSpec{}, errors.New("deeplink requires a 64-hex-character sha256")
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return DeepLinkSpec{}, errors.New("deeplink sha256 is not valid hex")
	}
	return DeepLinkSpec{Repo: repo, Ref: ref, SHA256: sha}, nil
}

// HandlerFunc processes a JSON-RPC 2.0 method invocation.
type HandlerFunc func(ctx context.Context, params json.RawMessage) (any, error)

// Server serves newline-delimited JSON-RPC 2.0 over a local IPC transport.
type Server struct {
	dataDir  string
	ln       net.Listener
	mu       sync.RWMutex
	handlers map[string]HandlerFunc
	wg       sync.WaitGroup
	closed   bool
}

// NewServer constructs an IPC server bound to dataDir.
func NewServer(dataDir string) *Server {
	return &Server{
		dataDir:  dataDir,
		handlers: make(map[string]HandlerFunc),
	}
}

// Register binds a JSON-RPC method handler.
func (s *Server) Register(method string, h HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = h
}

// Start begins listening and serving connections until ctx is cancelled or Close is called.
func (s *Server) Start(ctx context.Context) error {
	ln, err := listenIPC(s.dataDir)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				defer c.Close()
				s.handleConn(ctx, c)
			}(conn)
		}
	}()

	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()
	return nil
}

// Addr returns the listener address string.
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Close stops accepting new connections and waits for active handlers.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ln := s.ln
	s.mu.Unlock()

	var err error
	if ln != nil {
		err = ln.Close()
	}
	cleanupIPC(s.dataDir)
	s.wg.Wait()
	return err
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 4096), 1024*1024)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(Response{JSONRPC: "2.0", Error: &RPCError{Code: -32700, Message: "parse error"}})
			continue
		}
		resp := s.dispatch(ctx, req)
		_ = enc.Encode(resp)
	}
}

func (s *Server) dispatch(ctx context.Context, req Request) Response {
	s.mu.RLock()
	h, ok := s.handlers[req.Method]
	s.mu.RUnlock()
	if !ok {
		return Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
	res, err := h(ctx, req.Params)
	if err != nil {
		return Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32000, Message: err.Error()},
		}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32603, Message: err.Error()},
		}
	}
	return Response{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  raw,
	}
}

// Client sends JSON-RPC 2.0 calls to the local IPC server.
type Client struct {
	dataDir string
}

// NewClient returns a Client targeting dataDir.
func NewClient(dataDir string) *Client {
	return &Client{dataDir: dataDir}
}

// Call invokes a JSON-RPC 2.0 method and decodes the result into out (if non-nil).
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	conn, err := dialIPC(ctx, c.dataDir)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	var rawParams json.RawMessage
	if params != nil {
		rawParams, err = json.Marshal(params)
		if err != nil {
			return err
		}
	}
	req := Request{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  rawParams,
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return err
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("rpc error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	if out != nil && len(resp.Result) > 0 {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}
