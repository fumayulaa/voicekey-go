// Package applog provides a zero-dependency, bounded non-blocking, privacy-safe
// structured JSONL logger with size rotation, crash.log delta correlation, and
// offline log inspection for VoiceKey-Go.
package applog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// LogFileName is the active structured JSONL runtime log file.
	LogFileName = "voicekey.log"
	// CrashLogName is the crash output file managed by mygo/debug.SetCrashOutput.
	CrashLogName = "crash.log"
	// StateFileName stores the persisted boot/crash cursor state atomically.
	StateFileName = "runtime_state.json"

	DefaultMaxFileBytes int64 = 5 * 1024 * 1024 // 5 MiB per file
	DefaultMaxFiles     int   = 3               // active + 2 rotated (.1, .2)
	DefaultQueueSize    int   = 512

	maxCrashReadBytes int64 = 64 * 1024
	maxTailHashBytes  int64 = 4096
	maxAttrRunes      int   = 128
	maxOfflineLines   int   = 500
	maxOfflineBytes   int64 = 2 * 1024 * 1024
)

// DefaultLogDir returns the platform log directory matching mygo's PathLogs rule.
func DefaultLogDir(appName string) string {
	if strings.TrimSpace(appName) == "" {
		appName = "VoiceKey"
	}
	if runtime.GOOS == "darwin" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, "Library", "Logs", appName)
		}
	}
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, appName, "logs")
	}
	return filepath.Join(os.TempDir(), appName, "logs")
}

// BuildInfo carries immutable process/build metadata stamped on lifecycle events.
type BuildInfo struct {
	Version string
	Commit  string
	BootID  string
	PID     int
	OS      string
	Arch    string
}

// NewBootID generates a short random identifier for one process lifetime.
func NewBootID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%x", time.Now().UnixNano())
}

// Options configures a Logger instance.
type Options struct {
	Dir          string
	MaxFileBytes int64
	MaxFiles     int
	QueueSize    int
	Debug        bool
	Build        BuildInfo
	// writeHook is an optional test seam invoked before writing a batch to disk.
	writeHook func(batch []byte)
}

// RuntimeState persists crash.log cursors and clean-shutdown markers across runs.
type RuntimeState struct {
	Initialized      bool   `json:"initialized"`
	BootID           string `json:"boot_id"`
	PID              int    `json:"pid"`
	Version          string `json:"version"`
	Commit           string `json:"commit"`
	CleanShutdown    bool   `json:"clean_shutdown"`
	QuitSource       string `json:"quit_source,omitempty"`
	CrashSize        int64  `json:"crash_size"`
	CrashMtimeNS     int64  `json:"crash_mtime_ns"`
	CrashTailHash    string `json:"crash_tail_hash,omitempty"`
	LastAbnormalExit string `json:"last_abnormal_exit,omitempty"`
	LastAbnormalAt   string `json:"last_abnormal_at,omitempty"`
	LastCrashSignal  string `json:"last_crash_signal,omitempty"`
	LastCrashFrame   string `json:"last_crash_frame,omitempty"`
	UpdatedAt        string `json:"updated_at"`
}

// StartupAnomaly describes any abnormal termination observed from the previous run.
type StartupAnomaly struct {
	Kind           string `json:"kind,omitempty"` // "", "previous_crash_detected", "unclean_exit"
	PrevBootID     string `json:"prev_boot_id,omitempty"`
	PrevPID        int    `json:"prev_pid,omitempty"`
	PrevQuitSource string `json:"prev_quit_source,omitempty"`
	CrashBytes     int64  `json:"crash_bytes,omitempty"`
	CrashSignal    string `json:"crash_signal,omitempty"`
	CrashFrame     string `json:"crash_frame,omitempty"`
	DetectedAt     string `json:"detected_at,omitempty"`
	BaselineInit   bool   `json:"baseline_init,omitempty"`
}

// allowedKeys enforces a strict metadata whitelist so transcripts, titles,
// arguments, deeplinks, clipboard contents, credentials, and raw errors never
// enter the runtime log even in debug mode.
var allowedKeys = map[string]struct{}{
	"event":              {},
	"boot_id":            {},
	"prev_boot_id":       {},
	"version":            {},
	"commit":             {},
	"pid":                {},
	"prev_pid":           {},
	"os":                 {},
	"arch":               {},
	"elevated":           {},
	"hook_installed":     {},
	"accessibility":      {},
	"session_id":         {},
	"segment":            {},
	"mode":               {},
	"channel":            {},
	"provider":           {},
	"stop_reason":        {},
	"outcome":            {},
	"focus_changed":      {},
	"pending_confirm":    {},
	"app_name":           {},
	"duration_ms":        {},
	"latency_ms":         {},
	"stage":              {},
	"char_count":         {},
	"window":             {},
	"action":             {},
	"source":             {},
	"quitting":           {},
	"error_code":         {},
	"log_dropped":        {},
	"hot_dropped":        {},
	"replay_dropped":     {},
	"audio_dropped":      {},
	"write_errors":       {},
	"uptime_sec":         {},
	"crash_bytes_delta":  {},
	"crash_signal":       {},
	"crash_frame":        {},
	"last_abnormal_exit": {},
	"reloaded":           {},
	"providers":          {},
	"mics":               {},
	"debug":              {},
	"baseline_init":      {},
	"clean":              {},
}

var validErrorCodes = map[string]struct{}{
	"":                  {},
	"none":              {},
	"timeout":           {},
	"canceled":          {},
	"clipboard_error":   {},
	"uipi_blocked":      {},
	"permission_denied": {},
	"not_found":         {},
	"ipc_error":         {},
	"spawn_failed":      {},
	"provider_error":    {},
	"internal_error":    {},
	"empty_transcript":  {},
	"focus_changed":     {},
	"audio_error":       {},
	"auth_error":        {},
	"rate_limited":      {},
	"network_error":     {},
	"no_provider":       {},
	"paste_failed":      {},
	"type_failed":       {},
}

// NormalizeErrorCode maps an arbitrary error code or raw provider error string
// into a strict finite enum so unredacted messages, URLs, tokens, or stack text
// can never enter error_code fields.
func NormalizeErrorCode(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if _, ok := validErrorCodes[low]; ok {
		return low
	}
	switch {
	case strings.Contains(low, "empty transcript") || strings.Contains(low, "no speech") || strings.Contains(s, "未检测到语音") || strings.Contains(s, "识别为空") || strings.Contains(s, "无语音"):
		return "empty_transcript"
	case strings.Contains(low, "focus") || strings.Contains(s, "焦点") || strings.Contains(s, "目标窗口"):
		return "focus_changed"
	case strings.Contains(low, "rich content") || strings.Contains(low, "clipboard") || strings.Contains(s, "剪贴板") || strings.Contains(s, "富文本"):
		return "clipboard_error"
	case strings.Contains(low, "uipi") || strings.Contains(low, "elevat") || strings.Contains(s, "管理员权限"):
		return "uipi_blocked"
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline") || strings.Contains(s, "超时"):
		return "timeout"
	case strings.Contains(low, "cancel") || strings.Contains(s, "取消"):
		return "canceled"
	case strings.Contains(low, "401") || strings.Contains(low, "403") || strings.Contains(low, "unauthor") || strings.Contains(low, "auth"):
		return "auth_error"
	case strings.Contains(low, "429") || strings.Contains(low, "rate limit") || strings.Contains(low, "quota"):
		return "rate_limited"
	case strings.Contains(low, "permission") || strings.Contains(low, "access is denied") || strings.Contains(low, "accessibility") || strings.Contains(s, "辅助功能") || strings.Contains(s, "权限"):
		return "permission_denied"
	case strings.Contains(low, "audio") || strings.Contains(low, "microphone") || strings.Contains(low, "capture") || strings.Contains(s, "麦克风"):
		return "audio_error"
	case strings.Contains(low, "ipc") || strings.Contains(low, "socket"):
		return "ipc_error"
	case strings.Contains(low, "executable") || strings.Contains(low, "spawn"):
		return "spawn_failed"
	case strings.Contains(low, "paste") || strings.Contains(s, "粘贴"):
		return "paste_failed"
	case strings.Contains(low, "dial") || strings.Contains(low, "dns") || strings.Contains(low, "connection") || strings.Contains(low, "eof") || strings.Contains(low, "network"):
		return "network_error"
	default:
		return "provider_error"
	}
}

// ClassifyError maps an arbitrary Go error into a safe, whitelisted error code
// without exposing raw error strings (which may contain URLs, tokens, or paths).
func ClassifyError(err error) string {
	if err == nil {
		return "none"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, os.ErrPermission) {
		return "permission_denied"
	}
	if errors.Is(err, os.ErrNotExist) {
		return "not_found"
	}
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "no such file") || strings.Contains(low, "executable") || strings.Contains(low, "spawn") {
		return "spawn_failed"
	}
	code := NormalizeErrorCode(err.Error())
	if code == "" {
		return "internal_error"
	}
	return code
}

type logEntry struct {
	ts    time.Time
	level slog.Level
	event string
	attrs []slog.Attr
}

// Logger is an async, non-blocking JSONL logger with bounded queue and rotation.
type Logger struct {
	dir          string
	logPath      string
	crashPath    string
	statePath    string
	maxFileBytes int64
	maxFiles     int
	minLevel     slog.Level
	build        BuildInfo
	writeHook    func([]byte)

	sendMu      sync.RWMutex
	closed      atomic.Bool
	ch          chan logEntry
	done        chan struct{}
	dropped     atomic.Uint64
	writeErrors atomic.Uint64

	stateMu        sync.Mutex
	state          RuntimeState
	quitIntent     string
	lastAbnormal   string
	lastAbnormalAt string
}

// Open initializes a Logger writing to opts.Dir. File/directory creation errors
// degrade cleanly without failing startup.
func Open(opts Options) *Logger {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = DefaultLogDir("VoiceKey")
	}
	maxBytes := opts.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxFileBytes
	}
	maxFiles := opts.MaxFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	qSize := opts.QueueSize
	if qSize <= 0 {
		qSize = DefaultQueueSize
	}
	minLvl := slog.LevelInfo
	if opts.Debug {
		minLvl = slog.LevelDebug
	}
	b := opts.Build
	if b.BootID == "" {
		b.BootID = NewBootID()
	}
	if b.PID == 0 {
		b.PID = os.Getpid()
	}
	if b.OS == "" {
		b.OS = runtime.GOOS
	}
	if b.Arch == "" {
		b.Arch = runtime.GOARCH
	}

	_ = os.MkdirAll(dir, 0o700)

	l := &Logger{
		dir:          dir,
		logPath:      filepath.Join(dir, LogFileName),
		crashPath:    filepath.Join(dir, CrashLogName),
		statePath:    filepath.Join(dir, StateFileName),
		maxFileBytes: maxBytes,
		maxFiles:     maxFiles,
		minLevel:     minLvl,
		build:        b,
		writeHook:    opts.writeHook,
		ch:           make(chan logEntry, qSize),
		done:         make(chan struct{}),
	}
	go l.writerLoop()
	return l
}

// Dir returns the active log directory path.
func (l *Logger) Dir() string {
	if l == nil {
		return ""
	}
	return l.dir
}

// LogPath returns the active voicekey.log path.
func (l *Logger) LogPath() string {
	if l == nil {
		return ""
	}
	return l.logPath
}

// BootID returns the current run's boot identifier.
func (l *Logger) BootID() string {
	if l == nil {
		return ""
	}
	return l.build.BootID
}

// Dropped returns the cumulative count of dropped log entries due to queue overflow.
func (l *Logger) Dropped() uint64 {
	if l == nil {
		return 0
	}
	return l.dropped.Load()
}

// WriteErrors returns the cumulative count of degraded disk write/rotate errors.
func (l *Logger) WriteErrors() uint64 {
	if l == nil {
		return 0
	}
	return l.writeErrors.Load()
}

// LastAbnormalExit returns the most recently recorded abnormal exit kind, if any.
func (l *Logger) LastAbnormalExit() string {
	if l == nil {
		return ""
	}
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	return l.lastAbnormal
}

// Event enqueues one structured event without blocking. Safe for concurrent use
// and safe to call after Close().
func (l *Logger) Event(level slog.Level, event string, attrs ...slog.Attr) {
	if l == nil || level < l.minLevel {
		return
	}
	if l.closed.Load() {
		l.dropped.Add(1)
		return
	}
	cleanEvent := sanitizeString(event)
	if cleanEvent == "" {
		cleanEvent = "event"
	}
	filtered := filterAttrs(attrs)

	l.sendMu.RLock()
	if l.closed.Load() {
		l.sendMu.RUnlock()
		l.dropped.Add(1)
		return
	}
	select {
	case l.ch <- logEntry{
		ts:    time.Now().UTC(),
		level: level,
		event: cleanEvent,
		attrs: filtered,
	}:
	default:
		l.dropped.Add(1)
	}
	l.sendMu.RUnlock()
}

// Info logs an INFO-level event.
func (l *Logger) Info(event string, attrs ...slog.Attr) {
	l.Event(slog.LevelInfo, event, attrs...)
}

// Warn logs a WARN-level event.
func (l *Logger) Warn(event string, attrs ...slog.Attr) {
	l.Event(slog.LevelWarn, event, attrs...)
}

// Error logs an ERROR-level event.
func (l *Logger) Error(event string, attrs ...slog.Attr) {
	l.Event(slog.LevelError, event, attrs...)
}

// Debug logs a DEBUG-level event (only emitted when Debug is enabled).
func (l *Logger) Debug(event string, attrs ...slog.Attr) {
	l.Event(slog.LevelDebug, event, attrs...)
}

// Close stops accepting new events and waits up to timeout for queued records
// to flush to disk. Safe to call multiple times.
func (l *Logger) Close(timeout time.Duration) {
	if l == nil {
		return
	}
	l.sendMu.Lock()
	if l.closed.Swap(true) {
		l.sendMu.Unlock()
		return
	}
	close(l.ch)
	l.sendMu.Unlock()

	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	select {
	case <-l.done:
	case <-time.After(timeout):
	}
}

func (l *Logger) writerLoop() {
	defer close(l.done)
	var batchBuf bytes.Buffer
	h := slog.NewJSONHandler(&batchBuf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			if a.Key == slog.MessageKey {
				return slog.String("event", a.Value.String())
			}
			return a
		},
	})

	encodeEntry := func(e logEntry) {
		r := slog.NewRecord(e.ts, e.level, e.event, 0)
		r.AddAttrs(
			slog.String("ts", e.ts.Format(time.RFC3339Nano)),
			slog.String("boot_id", l.build.BootID),
			slog.Int("pid", l.build.PID),
		)
		r.AddAttrs(e.attrs...)
		_ = h.Handle(context.Background(), r)
	}

	var curFile *os.File
	var curSize int64
	defer func() {
		if curFile != nil {
			_ = curFile.Close()
		}
	}()

	ensureOpen := func() bool {
		if curFile != nil {
			return true
		}
		f, err := os.OpenFile(l.logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			l.writeErrors.Add(1)
			return false
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			l.writeErrors.Add(1)
			return false
		}
		curFile = f
		curSize = info.Size()
		return true
	}

	rotate := func() {
		if curFile != nil {
			_ = curFile.Close()
			curFile = nil
			curSize = 0
		}
		if l.maxFiles <= 1 {
			_ = os.Remove(l.logPath)
			return
		}
		// Keep at most l.maxFiles total files INCLUDING active voicekey.log:
		// for MaxFiles=3 -> voicekey.log, voicekey.log.1, voicekey.log.2.
		maxBackup := l.maxFiles - 1
		oldest := fmt.Sprintf("%s.%d", l.logPath, maxBackup)
		_ = os.Remove(oldest)
		for i := maxBackup - 1; i >= 1; i-- {
			src := fmt.Sprintf("%s.%d", l.logPath, i)
			dst := fmt.Sprintf("%s.%d", l.logPath, i+1)
			if _, err := os.Stat(src); err == nil {
				_ = os.Remove(dst)
				if err := os.Rename(src, dst); err != nil {
					l.writeErrors.Add(1)
				}
			}
		}
		firstBackup := fmt.Sprintf("%s.1", l.logPath)
		_ = os.Remove(firstBackup)
		if err := os.Rename(l.logPath, firstBackup); err != nil {
			// On Windows, AV/handle contention can briefly block rename; truncate in place as degradation.
			l.writeErrors.Add(1)
			if tf, terr := os.OpenFile(l.logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600); terr == nil {
				_ = tf.Close()
			}
		}
	}

	flushBatch := func() {
		if batchBuf.Len() == 0 {
			return
		}
		data := batchBuf.Bytes()
		if l.writeHook != nil {
			l.writeHook(data)
		}
		if ensureOpen() {
			if curSize > 0 && curSize+int64(len(data)) > l.maxFileBytes {
				rotate()
				if !ensureOpen() {
					batchBuf.Reset()
					return
				}
			}
			n, err := curFile.Write(data)
			if err != nil {
				l.writeErrors.Add(1)
				_ = curFile.Close()
				curFile = nil
				curSize = 0
			} else {
				curSize += int64(n)
			}
		}
		batchBuf.Reset()
	}

	for first := range l.ch {
		encodeEntry(first)
		// Drain up to 63 more immediately available entries into a single write batch.
		for i := 0; i < 63; i++ {
			select {
			case next, ok := <-l.ch:
				if !ok {
					flushBatch()
					return
				}
				encodeEntry(next)
			default:
				i = 64
			}
		}
		flushBatch()
	}
	flushBatch()
}

// InspectStartupCrash compares crash.log and runtime_state.json BEFORE mygo's
// App.Run() can truncate crash.log (>1 MiB). On the very first boot it creates
// a baseline without falsely reporting historical crashes.
func (l *Logger) InspectStartupCrash() StartupAnomaly {
	if l == nil {
		return StartupAnomaly{}
	}
	l.stateMu.Lock()
	defer l.stateMu.Unlock()

	prev, hasPrev := loadRuntimeState(l.statePath)
	curSize, curMtime, curHash := statCrashFile(l.crashPath)
	nowStr := time.Now().UTC().Format(time.RFC3339)

	if !hasPrev || !prev.Initialized {
		l.state = RuntimeState{
			Initialized:   true,
			BootID:        l.build.BootID,
			PID:           l.build.PID,
			Version:       l.build.Version,
			Commit:        l.build.Commit,
			CleanShutdown: false,
			CrashSize:     curSize,
			CrashMtimeNS:  curMtime,
			CrashTailHash: curHash,
			UpdatedAt:     nowStr,
		}
		_ = saveRuntimeStateAtomic(l.statePath, l.state)
		return StartupAnomaly{BaselineInit: true}
	}

	anomaly := StartupAnomaly{
		PrevBootID:     prev.BootID,
		PrevPID:        prev.PID,
		PrevQuitSource: prev.QuitSource,
	}

	hasNewCrash := false
	var deltaBytes int64
	var crashScanOffset int64
	if curSize > prev.CrashSize {
		hasNewCrash = true
		deltaBytes = curSize - prev.CrashSize
		crashScanOffset = prev.CrashSize
	} else if curSize > 0 && (curSize < prev.CrashSize || curMtime != prev.CrashMtimeNS) && curHash != prev.CrashTailHash {
		// crash.log was truncated/rotated and new crash content was written.
		hasNewCrash = true
		deltaBytes = curSize
		crashScanOffset = 0
	}

	lastAbnormal := prev.LastAbnormalExit
	lastAbnormalAt := prev.LastAbnormalAt
	lastCrashSig := prev.LastCrashSignal
	lastCrashFrame := prev.LastCrashFrame

	if hasNewCrash {
		_, sig, frame := scanLatestCrashInFile(l.crashPath, crashScanOffset)
		anomaly.Kind = "previous_crash_detected"
		anomaly.CrashBytes = deltaBytes
		anomaly.CrashSignal = sig
		anomaly.CrashFrame = frame
		anomaly.DetectedAt = nowStr
		lastAbnormal = "previous_crash_detected"
		lastAbnormalAt = nowStr
		if sig != "" && sig != "unknown" {
			lastCrashSig, lastCrashFrame = sig, frame
		}
	} else if !prev.CleanShutdown && prev.QuitSource != "session_ending" {
		anomaly.Kind = "unclean_exit"
		anomaly.DetectedAt = nowStr
		lastAbnormal = "unclean_exit"
		lastAbnormalAt = nowStr
	}

	l.lastAbnormal = lastAbnormal
	l.lastAbnormalAt = lastAbnormalAt
	l.state = RuntimeState{
		Initialized:      true,
		BootID:           l.build.BootID,
		PID:              l.build.PID,
		Version:          l.build.Version,
		Commit:           l.build.Commit,
		CleanShutdown:    false,
		CrashSize:        curSize,
		CrashMtimeNS:     curMtime,
		CrashTailHash:    curHash,
		LastAbnormalExit: lastAbnormal,
		LastAbnormalAt:   lastAbnormalAt,
		LastCrashSignal:  lastCrashSig,
		LastCrashFrame:   lastCrashFrame,
		UpdatedAt:        nowStr,
	}
	_ = saveRuntimeStateAtomic(l.statePath, l.state)
	return anomaly
}

// SyncPostRunBaseline re-reads crash.log size/mtime/hash after mygo.App.Run()
// starts (WhenReady), ensuring a >1 MiB framework startup truncation does not
// cause a false crash alert on the following launch.
func (l *Logger) SyncPostRunBaseline() {
	if l == nil {
		return
	}
	l.stateMu.Lock()
	defer l.stateMu.Unlock()

	curSize, curMtime, curHash := statCrashFile(l.crashPath)
	l.state.Initialized = true
	l.state.BootID = l.build.BootID
	l.state.PID = l.build.PID
	l.state.Version = l.build.Version
	l.state.Commit = l.build.Commit
	l.state.CleanShutdown = false
	l.state.CrashSize = curSize
	l.state.CrashMtimeNS = curMtime
	l.state.CrashTailHash = curHash
	l.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = saveRuntimeStateAtomic(l.statePath, l.state)
}

// RecordQuitIntent records why a quit was requested without marking shutdown clean yet.
func (l *Logger) RecordQuitIntent(source string) {
	if l == nil {
		return
	}
	src := sanitizeString(source)
	if src == "" {
		src = "unknown"
	}
	l.stateMu.Lock()
	if l.quitIntent == "" || (src != "before_quit" && !(l.quitIntent == "ipc_restart" && src == "ipc_quit")) {
		l.quitIntent = src
	}
	l.state.QuitSource = l.quitIntent
	l.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = saveRuntimeStateAtomic(l.statePath, l.state)
	l.stateMu.Unlock()
	l.Info("quit_intent", slog.String("source", src))
}

// ClearQuitIntent clears any pending quit intent when OnQuitCanceled fires.
func (l *Logger) ClearQuitIntent() {
	if l == nil {
		return
	}
	l.stateMu.Lock()
	prev := l.quitIntent
	l.quitIntent = ""
	l.state.QuitSource = ""
	l.state.CleanShutdown = false
	l.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = saveRuntimeStateAtomic(l.statePath, l.state)
	l.stateMu.Unlock()
	l.Info("quit_canceled", slog.String("source", prev))
}

// MarkCleanShutdown persists the clean-shutdown marker synchronously (call in OnQuit).
func (l *Logger) MarkCleanShutdown(fallbackSource string, uptime time.Duration, hotDrop, replayDrop, audioDrop uint64) {
	if l == nil {
		return
	}
	l.stateMu.Lock()
	src := l.quitIntent
	if src == "" {
		src = sanitizeString(fallbackSource)
	}
	if src == "" {
		src = "app_quit"
	}
	curSize, curMtime, curHash := statCrashFile(l.crashPath)
	l.state.Initialized = true
	l.state.BootID = l.build.BootID
	l.state.PID = l.build.PID
	l.state.CleanShutdown = true
	l.state.QuitSource = src
	l.state.CrashSize = curSize
	l.state.CrashMtimeNS = curMtime
	l.state.CrashTailHash = curHash
	l.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = saveRuntimeStateAtomic(l.statePath, l.state)
	l.stateMu.Unlock()

	l.Info("app_shutdown",
		slog.String("source", src),
		slog.Bool("clean", true),
		slog.Int64("uptime_sec", int64(uptime.Seconds())),
		slog.Uint64("log_dropped", l.Dropped()),
		slog.Uint64("hot_dropped", hotDrop),
		slog.Uint64("replay_dropped", replayDrop),
		slog.Uint64("audio_dropped", audioDrop),
		slog.Uint64("write_errors", l.WriteErrors()),
	)
}

var (
	reCrashHeader = regexp.MustCompile(`^(SIG[A-Z0-9]+|fatal error|panic):`)
	// Strict Go runtime stack function line at column 0 (no spaces/tabs, no query strings/args).
	reVKStackFunc = regexp.MustCompile(`^github\.com/[A-Za-z0-9._-]+/voicekey-go/([A-Za-z0-9_./*()[\]-]+)\(`)
	// Strict Go runtime source file line indented by a single tab, ending in .go:<line>.
	reVKStackFile = regexp.MustCompile(`^\t[^\t\r\n?&= ]*voicekey-go/([A-Za-z0-9_./-]+\.go:\d+)(?:\s|$)`)
)

// ExtractCrashSummary extracts ONLY a sanitized signal/fatal classification and
// first confirmed voicekey-go stack frame (symbol + .go:line) from a crash dump.
// It skips panic/fatal message lines completely and rejects query strings,
// arguments, and non-stack text so secrets in panic messages can never leak.
func ExtractCrashSummary(raw []byte) (signalKind string, topFrame string) {
	if len(raw) == 0 {
		return "unknown", ""
	}
	lines := strings.Split(string(raw), "\n")
	// Scan from the last crash header forward so multi-crash slices summarize the newest crash.
	start := -1
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimRight(lines[i], "\r")
		if m := reCrashHeader.FindStringSubmatch(line); len(m) >= 2 {
			start = i
			signalKind = m[1]
			break
		}
	}
	if start < 0 {
		return "unknown", ""
	}
	// Never match stack symbols on the header/panic message line itself; start at start+1.
	var funcSym, fileLine string
	limit := start + 120
	if limit > len(lines) {
		limit = len(lines)
	}
	for i := start + 1; i < limit; i++ {
		rawLine := strings.TrimRight(lines[i], "\r")
		if rawLine == "" {
			continue
		}
		if reCrashHeader.MatchString(rawLine) {
			break
		}
		// Match strictly paired Go stack lines: column-0 symbol line followed by tab-indented .go:line.
		// Never accept standalone tab-indented lines because Go runtime indents multi-line panic messages with '\t'.
		if m := reVKStackFunc.FindStringSubmatch(rawLine); len(m) >= 2 {
			candFunc := m[1]
			if i+1 < limit {
				nextLine := strings.TrimRight(lines[i+1], "\r")
				if fm := reVKStackFile.FindStringSubmatch(nextLine); len(fm) >= 2 {
					funcSym = candFunc
					fileLine = fm[1]
					break
				}
			}
		}
	}
	if funcSym != "" && fileLine != "" {
		topFrame = sanitizeString(funcSym + " @ " + fileLine)
	}
	return sanitizeString(signalKind), topFrame
}

// scanLatestCrashInFile scans forward from fromOffset (bounded) to locate the
// byte offset of the last crash header, then reads forward (<= 16 KiB) from
// that header so very large (>64 KiB) goroutine dumps never lose the crash header.
func scanLatestCrashInFile(path string, fromOffset int64) (count int, sig string, frame string) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "unknown", ""
	}
	defer f.Close()
	if fromOffset > 0 {
		if _, err := f.Seek(fromOffset, io.SeekStart); err != nil {
			return 0, "unknown", ""
		}
	}
	const maxScanBytes int64 = 4 * 1024 * 1024
	const forwardExtractBytes int64 = 16 * 1024

	br := bufio.NewReaderSize(io.LimitReader(f, maxScanBytes), 32*1024)
	offset := fromOffset
	lastHeaderOffset := int64(-1)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimRight(line, "\r\n")
			if reCrashHeader.Match(trimmed) {
				count++
				lastHeaderOffset = offset
			}
			offset += int64(len(line))
		}
		if readErr != nil {
			break
		}
	}
	if lastHeaderOffset < 0 {
		// Fallback: read forward from fromOffset if crash text lacked standard header.
		chunk := readForwardBounded(path, fromOffset, forwardExtractBytes)
		s, fr := ExtractCrashSummary(chunk)
		return count, s, fr
	}
	chunk := readForwardBounded(path, lastHeaderOffset, forwardExtractBytes)
	s, fr := ExtractCrashSummary(chunk)
	return count, s, fr
}

func readForwardBounded(path string, start, maxBytes int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil
		}
	}
	b, _ := io.ReadAll(io.LimitReader(f, maxBytes))
	return b
}

// ReadLogsOptions controls offline log & crash summary retrieval.
type ReadLogsOptions struct {
	Dir       string
	Lines     int
	MinLevel  string // "", "DEBUG", "INFO", "WARN", "ERROR"
	CrashOnly bool
}

// CrashSummaryReport is the sanitized offline crash report returned by vkctl logs --crash.
type CrashSummaryReport struct {
	CrashLogPresent  bool   `json:"crash_log_present"`
	CrashLogBytes    int64  `json:"crash_log_bytes"`
	CrashLogModTime  string `json:"crash_log_mod_time,omitempty"`
	CrashCount       int    `json:"crash_count"`
	LatestSignal     string `json:"latest_signal,omitempty"`
	LatestFrame      string `json:"latest_frame,omitempty"`
	LastAbnormalExit string `json:"last_abnormal_exit,omitempty"`
	LastAbnormalAt   string `json:"last_abnormal_at,omitempty"`
}

// LogsResult is the offline response for vkctl logs.
type LogsResult struct {
	LogDir   string              `json:"log_dir"`
	LogPath  string              `json:"log_path"`
	Lines    []json.RawMessage   `json:"lines,omitempty"`
	Count    int                 `json:"count"`
	MinLevel string              `json:"min_level,omitempty"`
	Crash    *CrashSummaryReport `json:"crash,omitempty"`
}

// ReadLogs reads bounded recent runtime log lines and/or a sanitized crash
// summary directly from disk without requiring a running daemon.
func ReadLogs(opts ReadLogsOptions) (LogsResult, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = DefaultLogDir("VoiceKey")
	}
	logPath := filepath.Join(dir, LogFileName)
	crashPath := filepath.Join(dir, CrashLogName)
	statePath := filepath.Join(dir, StateFileName)

	res := LogsResult{
		LogDir:   dir,
		LogPath:  logPath,
		MinLevel: strings.ToUpper(strings.TrimSpace(opts.MinLevel)),
	}

	if opts.CrashOnly {
		res.Crash = buildCrashSummaryReport(crashPath, statePath)
		return res, nil
	}

	limit := opts.Lines
	if limit <= 0 {
		limit = 50
	}
	if limit > maxOfflineLines {
		limit = maxOfflineLines
	}
	minLvl := parseLevel(res.MinLevel)

	// Read newest files first (.log, then .log.1 if needed) with a strict byte cap.
	candidates := []string{logPath, logPath + ".1"}
	var collected []json.RawMessage
	var readBudget = maxOfflineBytes
	for _, path := range candidates {
		if len(collected) >= limit || readBudget <= 0 {
			break
		}
		chunk, err := readTailBounded(path, readBudget)
		if err != nil || len(chunk) == 0 {
			continue
		}
		readBudget -= int64(len(chunk))
		rawLines := bytes.Split(chunk, []byte{'\n'})
		for i := len(rawLines) - 1; i >= 0 && len(collected) < limit; i-- {
			line := bytes.TrimSpace(rawLines[i])
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var meta struct {
				Level string `json:"level"`
			}
			if err := json.Unmarshal(line, &meta); err != nil {
				continue
			}
			if parseLevel(meta.Level) < minLvl {
				continue
			}
			cp := make([]byte, len(line))
			copy(cp, line)
			collected = append(collected, json.RawMessage(cp))
		}
	}
	// Restore chronological order (oldest -> newest).
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}
	res.Lines = collected
	res.Count = len(collected)
	res.Crash = buildCrashSummaryReport(crashPath, statePath)
	return res, nil
}

func buildCrashSummaryReport(crashPath, statePath string) *CrashSummaryReport {
	rep := &CrashSummaryReport{}
	if st, ok := loadRuntimeState(statePath); ok {
		rep.LastAbnormalExit = st.LastAbnormalExit
		rep.LastAbnormalAt = st.LastAbnormalAt
		rep.LatestSignal = st.LastCrashSignal
		rep.LatestFrame = st.LastCrashFrame
	}
	info, err := os.Stat(crashPath)
	if err != nil {
		return rep
	}
	rep.CrashLogPresent = true
	rep.CrashLogBytes = info.Size()
	rep.CrashLogModTime = info.ModTime().UTC().Format(time.RFC3339)
	if info.Size() == 0 {
		return rep
	}
	count, sig, frame := scanLatestCrashInFile(crashPath, 0)
	rep.CrashCount = count
	if sig != "" && sig != "unknown" {
		rep.LatestSignal, rep.LatestFrame = sig, frame
	}
	return rep
}

func parseLevel(s string) slog.Level {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN", "WARNING":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func filterAttrs(attrs []slog.Attr) []slog.Attr {
	if len(attrs) == 0 {
		return nil
	}
	out := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		if _, ok := allowedKeys[a.Key]; !ok {
			continue
		}
		switch a.Value.Kind() {
		case slog.KindString:
			val := a.Value.String()
			if a.Key == "error_code" {
				val = NormalizeErrorCode(val)
			} else {
				val = sanitizeString(val)
			}
			out = append(out, slog.String(a.Key, val))
		case slog.KindInt64, slog.KindUint64, slog.KindBool, slog.KindFloat64, slog.KindDuration:
			out = append(out, a)
		default:
			// Drop arbitrary struct/any/error values so raw objects never leak into logs.
		}
	}
	return out
}

func sanitizeString(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	n := 0
	for _, r := range s {
		if n >= maxAttrRunes {
			break
		}
		if r == '\n' || r == '\r' || r == '\t' {
			b.WriteByte(' ')
			n++
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

func statCrashFile(path string) (size int64, mtimeNS int64, tailHash string) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, ""
	}
	size = info.Size()
	mtimeNS = info.ModTime().UnixNano()
	if size <= 0 {
		return 0, mtimeNS, ""
	}
	tail, err := readTailBounded(path, maxTailHashBytes)
	if err != nil || len(tail) == 0 {
		return size, mtimeNS, ""
	}
	sum := sha256.Sum256(tail)
	return size, mtimeNS, hex.EncodeToString(sum[:8])
}

func readTailBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	sz := info.Size()
	if sz <= 0 {
		return nil, nil
	}
	start := int64(0)
	if sz > maxBytes {
		start = sz - maxBytes
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func readFileRangeBounded(path string, start, end, maxBytes int64) []byte {
	if end <= start {
		return nil
	}
	if end-start > maxBytes {
		start = end - maxBytes
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(f, end-start))
	return b
}

func loadRuntimeState(path string) (RuntimeState, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return RuntimeState{}, false
	}
	var st RuntimeState
	if err := json.Unmarshal(data, &st); err != nil {
		return RuntimeState{}, false
	}
	return st, true
}

func saveRuntimeStateAtomic(path string, st RuntimeState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		// Windows fallback if destination exists under brief lock contention.
		_ = os.Remove(path)
		if err2 := os.Rename(tmp, path); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}
