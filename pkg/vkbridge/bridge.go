// Package vkbridge provides a zero-idle-power loopback HTTP + WebSocket bridge
// for local IME plugins (such as official Xime v3.8.1 .xipk plugins) to access
// VoiceKey's multi-profile speech runtime without WakeLocks, polling timers,
// AccessibilityService, or persistent cloud WebSocket connections.
package vkbridge

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/internal/providers"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
	"github.com/fumayulaa/voicekey-go/pkg/vkprofile"
)

const (
	// DefaultAddr binds strictly to IPv4 loopback.
	DefaultAddr = "127.0.0.1:18766"
	// DefaultIdleGCDelay waits after the last active session finishes before
	// releasing unused Go heap pages back to the OS once (no repeating timer).
	DefaultIdleGCDelay = 20 * time.Second
	// TokenHeader is the preferred authentication header for local plugins.
	TokenHeader = "X-VoiceKey-Token"
	// MaxPCMFrameBytes bounds a single WS binary message (16kHz*2B*10s = 320KB).
	MaxPCMFrameBytes = 512 * 1024
)

// Config configures the local loopback bridge server.
type Config struct {
	// Addr must be a loopback host:port (e.g. "127.0.0.1:18766" or "127.0.0.1:0").
	Addr string
	// Token is the mandatory high-entropy shared secret. Empty token is rejected.
	Token string
	// Engine is the shared multi-profile VoiceKey engine.
	Engine *vkprofile.Engine
	// IdleGCDelay is the one-shot delay before calling runtime.GC + debug.FreeOSMemory
	// after active sessions return to zero. Zero uses DefaultIdleGCDelay; negative disables.
	IdleGCDelay time.Duration
	// OnPersistBundle is optionally invoked after POST /v1/profile updates the active profile.
	OnPersistBundle func(bundleJSON []byte)
	// OnIdleGC is an optional hook invoked when one-shot idle memory reclamation runs.
	OnIdleGC func()
}

// LastUtterance captures the latest recognition result and dual-channel candidates
// for display and one-tap replacement inside IME tool panels.
type LastUtterance struct {
	HasUtterance bool                       `json:"has_utterance"`
	SessionID    string                     `json:"session_id,omitempty"`
	ProfileID    string                     `json:"profile_id,omitempty"`
	ProviderID   string                     `json:"provider_id,omitempty"`
	FinalText    string                     `json:"final_text,omitempty"`
	LatencyMS    int64                      `json:"latency_ms,omitempty"`
	UpdatedAtMS  int64                      `json:"updated_at_ms,omitempty"`
	Candidates   []vkplugin.CandidateResult `json:"candidates,omitempty"`
}

// Server is a passive loopback HTTP/WS bridge backed by Go's netpoll (epoll_wait).
type Server struct {
	cfg    Config
	engine *vkprofile.Engine
	token  []byte

	ln   net.Listener
	http *http.Server

	activeSessions atomic.Int64
	idleGCRuns     atomic.Int64
	totalSessions  atomic.Int64

	gcMu    sync.Mutex
	gcGen   uint64
	gcTimer *time.Timer

	lastMu sync.RWMutex
	last   LastUtterance

	closed atomic.Bool
}

// LoadOrCreateToken reads a persisted hex secret from path or creates a fresh
// 256-bit (64 hex chars) token atomically with 0600 permissions.
func LoadOrCreateToken(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("vkbridge: token path is empty")
	}
	if raw, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(raw))
		if len(tok) >= 32 {
			return tok, nil
		}
	}
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("vkbridge: generate token: %w", err)
	}
	tok := hex.EncodeToString(buf[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("vkbridge: mkdir token dir: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("vkbridge: write token: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("vkbridge: persist token: %w", err)
	}
	return tok, nil
}

// ValidateLoopbackAddr verifies addr resolves strictly to loopback (127.0.0.1 / ::1 / localhost).
func ValidateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("vkbridge: invalid listen addr %q: %w", addr, err)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("vkbridge: refusing non-loopback bind address %q", addr)
	}
	return nil
}

// Start binds the loopback TCP listener and starts serving HTTP + WebSocket requests.
func Start(cfg Config) (*Server, error) {
	if cfg.Engine == nil {
		return nil, errors.New("vkbridge: engine is nil")
	}
	if strings.TrimSpace(cfg.Addr) == "" {
		cfg.Addr = DefaultAddr
	}
	if err := ValidateLoopbackAddr(cfg.Addr); err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(cfg.Token)
	if len(tok) < 16 {
		return nil, errors.New("vkbridge: token must be at least 16 characters")
	}
	if cfg.IdleGCDelay == 0 {
		cfg.IdleGCDelay = DefaultIdleGCDelay
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("vkbridge: listen %s: %w", cfg.Addr, err)
	}

	s := &Server{
		cfg:    cfg,
		engine: cfg.Engine,
		token:  []byte(tok),
		ln:     ln,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", s.withAuth(s.handleHealth))
	mux.HandleFunc("/v1/profiles", s.withAuth(s.handleProfiles))
	mux.HandleFunc("/v1/profile", s.withAuth(s.handleSetProfile))
	mux.HandleFunc("/v1/last", s.withAuth(s.handleLast))
	mux.HandleFunc("/v1/ws", s.withAuth(s.handleWS))

	s.http = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		_ = s.http.Serve(ln)
	}()

	return s, nil
}

// Addr returns the bound loopback address (useful when listening on port 0).
func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Port returns the bound TCP port.
func (s *Server) Port() int {
	if s.ln == nil {
		return 0
	}
	if tcp, ok := s.ln.Addr().(*net.TCPAddr); ok {
		return tcp.Port
	}
	return 0
}

// ActiveSessions returns the current number of active speech sessions.
func (s *Server) ActiveSessions() int64 {
	return s.activeSessions.Load()
}

// IdleGCRuns returns how many times one-shot idle memory reclamation ran.
func (s *Server) IdleGCRuns() int64 {
	return s.idleGCRuns.Load()
}

// Last returns a snapshot of the most recent utterance.
func (s *Server) Last() LastUtterance {
	s.lastMu.RLock()
	defer s.lastMu.RUnlock()
	cp := s.last
	if len(s.last.Candidates) > 0 {
		cp.Candidates = append([]vkplugin.CandidateResult(nil), s.last.Candidates...)
	}
	return cp
}

// Close shuts down the loopback server and cancels any pending one-shot idle GC timer.
func (s *Server) Close(ctx context.Context) error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.cancelIdleGC()
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) cancelIdleGC() {
	s.gcMu.Lock()
	s.gcGen++
	if s.gcTimer != nil {
		s.gcTimer.Stop()
		s.gcTimer = nil
	}
	s.gcMu.Unlock()
}

func (s *Server) scheduleIdleGCIfQuiet() {
	if s.cfg.IdleGCDelay < 0 || s.closed.Load() {
		return
	}
	if s.activeSessions.Load() != 0 {
		return
	}
	s.gcMu.Lock()
	s.gcGen++
	gen := s.gcGen
	if s.gcTimer != nil {
		s.gcTimer.Stop()
	}
	s.gcTimer = time.AfterFunc(s.cfg.IdleGCDelay, func() {
		s.gcMu.Lock()
		if s.gcGen != gen || s.closed.Load() {
			s.gcMu.Unlock()
			return
		}
		s.gcTimer = nil
		s.gcMu.Unlock()

		if s.activeSessions.Load() != 0 {
			return
		}
		providers.CloseIdleConnections()
		runtime.GC()
		debug.FreeOSMemory()
		s.idleGCRuns.Add(1)
		if s.cfg.OnIdleGC != nil {
			s.cfg.OnIdleGC()
		}
	})
	s.gcMu.Unlock()
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isLoopbackRemote(r.RemoteAddr) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "loopback_only"})
			return
		}
		supplied := extractToken(r)
		if len(supplied) != len(s.token) || subtle.ConstantTimeCompare([]byte(supplied), s.token) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func extractToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get(TokenHeader)); tok != "" {
		return tok
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	profiles := s.engine.ListProfiles()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"addr":            s.Addr(),
		"active_profile":  s.engine.ActiveProfileID(),
		"profiles_count":  len(profiles),
		"active_sessions": s.activeSessions.Load(),
		"total_sessions":  s.totalSessions.Load(),
		"idle_gc_runs":    s.idleGCRuns.Load(),
	})
}

func (s *Server) handleProfiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_profile": s.engine.ActiveProfileID(),
		"profiles":       s.engine.ListProfiles(),
	})
}

func (s *Server) handleSetProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	var req struct {
		ProfileID string `json:"profile_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	pid := strings.TrimSpace(req.ProfileID)
	if pid == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "profile_id_required"})
		return
	}
	if err := s.engine.SetActiveProfile(pid); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if s.cfg.OnPersistBundle != nil {
		if raw, err := s.engine.BundleJSON(); err == nil {
			s.cfg.OnPersistBundle(raw)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"active_profile": s.engine.ActiveProfileID(),
		"profiles":       s.engine.ListProfiles(),
	})
}

func (s *Server) handleLast(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	writeJSON(w, http.StatusOK, s.Last())
}

type wsClientMsg struct {
	Type      string `json:"type"`
	ProfileID string `json:"profile_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// Strictly disable permessage-deflate on loopback to avoid double gzip CPU waste.
		CompressionMode:    websocket.CompressionDisabled,
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(MaxPCMFrameBytes)
	defer conn.CloseNow()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var writeMu sync.Mutex
	sendJSON := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, wcancel := context.WithTimeout(ctx, 3*time.Second)
		_ = conn.Write(wctx, websocket.MessageText, b)
		wcancel()
	}

	var (
		sessMu     sync.Mutex
		activeSess vkplugin.Session
		sessCancel context.CancelFunc
		sessID     string
		profID     string
		latestCand []vkplugin.CandidateResult
		doneCh     chan struct{}
		counted    bool
	)

	finishCounting := func() {
		sessMu.Lock()
		wasCounted := counted
		counted = false
		sessMu.Unlock()
		if wasCounted {
			s.activeSessions.Add(-1)
			s.scheduleIdleGCIfQuiet()
		}
	}

	cleanupSession := func(doCancel bool) {
		sessMu.Lock()
		sess := activeSess
		sc := sessCancel
		activeSess = nil
		sessCancel = nil
		sessMu.Unlock()
		if sess != nil && doCancel {
			_ = sess.Cancel()
		}
		if sc != nil {
			sc()
		}
		finishCounting()
	}
	defer cleanupSession(true)

	startSession := func(reqProfileID, reqSessionID string) error {
		sessMu.Lock()
		if activeSess != nil {
			sessMu.Unlock()
			return errors.New("session_already_active")
		}
		sessMu.Unlock()

		s.cancelIdleGC()
		s.activeSessions.Add(1)
		n := s.totalSessions.Add(1)
		if reqSessionID == "" {
			reqSessionID = fmt.Sprintf("ws-%d", n)
		}

		_, resolvedProf, err := s.engine.ResolveProvider(reqProfileID)
		if err != nil {
			s.activeSessions.Add(-1)
			s.scheduleIdleGCIfQuiet()
			return err
		}

		sctx, scancel := context.WithCancel(context.Background())
		localDone := make(chan struct{})
		var doneOnce sync.Once
		markDone := func() {
			doneOnce.Do(func() { close(localDone) })
		}

		sctx = vkplugin.WithCandidateObserver(sctx, func(_ string, final bool, cands []vkplugin.CandidateResult) {
			cp := append([]vkplugin.CandidateResult(nil), cands...)
			sessMu.Lock()
			latestCand = cp
			sessMu.Unlock()
			sendJSON(map[string]any{
				"type":       "candidates",
				"final":      final,
				"candidates": cp,
			})
		})

		sess, err := s.engine.StartSession(sctx, resolvedProf, reqSessionID, func(ev vkplugin.TranscriptEvent) {
			switch ev.Type {
			case vkplugin.EventPartial:
				sendJSON(map[string]any{
					"type":     "partial",
					"provider": ev.ProviderID,
					"text":     ev.Text,
				})
			case vkplugin.EventFinal:
				sessMu.Lock()
				cands := append([]vkplugin.CandidateResult(nil), latestCand...)
				curSessID := sessID
				curProfID := profID
				sessMu.Unlock()

				if strings.TrimSpace(ev.Text) != "" || len(cands) > 0 {
					s.lastMu.Lock()
					s.last = LastUtterance{
						HasUtterance: true,
						SessionID:    curSessID,
						ProfileID:    curProfID,
						ProviderID:   ev.ProviderID,
						FinalText:    ev.Text,
						LatencyMS:    ev.LatencyMS,
						UpdatedAtMS:  time.Now().UnixMilli(),
						Candidates:   cands,
					}
					s.lastMu.Unlock()
				}

				sendJSON(map[string]any{
					"type":       "final",
					"provider":   ev.ProviderID,
					"text":       ev.Text,
					"latency_ms": ev.LatencyMS,
					"candidates": cands,
				})
				markDone()
			case vkplugin.EventError, vkplugin.EventAuthExpired:
				sendJSON(map[string]any{
					"type":      "error",
					"provider":  ev.ProviderID,
					"code":      ev.Code,
					"retryable": ev.Retryable,
					"message":   ev.Message,
				})
				markDone()
			}
		})
		if err != nil {
			scancel()
			s.activeSessions.Add(-1)
			s.scheduleIdleGCIfQuiet()
			return err
		}

		sessMu.Lock()
		activeSess = sess
		sessCancel = scancel
		sessID = reqSessionID
		profID = resolvedProf
		latestCand = nil
		doneCh = localDone
		counted = true
		sessMu.Unlock()

		sendJSON(map[string]any{
			"type":       "started",
			"session_id": reqSessionID,
			"profile_id": resolvedProf,
		})
		return nil
	}

	for {
		msgType, data, err := conn.Read(ctx)
		if err != nil {
			return
		}

		switch msgType {
		case websocket.MessageBinary:
			// Raw 16kHz / 16bit / mono PCM binary frame (zero gzip overhead).
			if len(data) < 2 {
				continue
			}
			sessMu.Lock()
			sess := activeSess
			sessMu.Unlock()
			if sess == nil {
				// Auto-start with active profile if client streams raw PCM directly.
				if err := startSession("", ""); err != nil {
					sendJSON(map[string]any{"type": "error", "message": err.Error()})
					return
				}
				sessMu.Lock()
				sess = activeSess
				sessMu.Unlock()
			}
			pcm := dsp.PCM16BytesToInt16(data)
			if err := sess.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: pcm}); err != nil {
				sendJSON(map[string]any{"type": "error", "message": err.Error()})
			}

		case websocket.MessageText:
			var cmd wsClientMsg
			if err := json.Unmarshal(data, &cmd); err != nil {
				sendJSON(map[string]any{"type": "error", "message": "invalid_json"})
				continue
			}
			switch strings.ToLower(strings.TrimSpace(cmd.Type)) {
			case "start":
				if err := startSession(cmd.ProfileID, cmd.SessionID); err != nil {
					sendJSON(map[string]any{"type": "error", "message": err.Error()})
					return
				}
			case "stop":
				sessMu.Lock()
				sess := activeSess
				localDone := doneCh
				sessMu.Unlock()
				if sess != nil {
					fctx, fcancel := context.WithTimeout(context.Background(), 5*time.Second)
					err := sess.Finish(fctx)
					fcancel()
					if err != nil {
						sendJSON(map[string]any{"type": "error", "message": err.Error()})
					} else if localDone != nil {
						select {
						case <-localDone:
						case <-time.After(4 * time.Second):
						}
					}
					cleanupSession(false)
				}
				sendJSON(map[string]any{"type": "done"})
				_ = conn.Close(websocket.StatusNormalClosure, "done")
				return
			case "cancel":
				cleanupSession(true)
				sendJSON(map[string]any{"type": "cancelled"})
				_ = conn.Close(websocket.StatusNormalClosure, "cancelled")
				return
			case "ping":
				sendJSON(map[string]any{"type": "pong"})
			}
		}
	}
}
