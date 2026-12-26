package applog

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRotationCapsAtMaxFilesIncludingActive(t *testing.T) {
	dir := t.TempDir()
	lg := Open(Options{
		Dir:          dir,
		MaxFileBytes: 400, // tiny threshold to force multiple rotations
		MaxFiles:     3,   // active + .1 + .2 ONLY
		QueueSize:    256,
		Build:        BuildInfo{Version: "1.0.7", Commit: "abc1234", BootID: "boot-rot", PID: 1001},
	})
	for i := 0; i < 60; i++ {
		lg.Info("session_end",
			slog.Int("segment", i),
			slog.String("provider", "doubao"),
			slog.String("stop_reason", "manual"),
			slog.Int("char_count", 12),
		)
	}
	lg.Close(2 * time.Second)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var logFiles []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), LogFileName) {
			logFiles = append(logFiles, e.Name())
		}
	}
	if len(logFiles) > 3 {
		t.Fatalf("expected at most 3 log files including active file, got %d: %v", len(logFiles), logFiles)
	}
	if _, err := os.Stat(filepath.Join(dir, LogFileName+".3")); !os.IsNotExist(err) {
		t.Fatalf("unexpected .3 rotated file exists")
	}

	res, err := ReadLogs(ReadLogsOptions{Dir: dir, Lines: 10})
	if err != nil {
		t.Fatalf("ReadLogs: %v", err)
	}
	if res.Count == 0 || res.Count > 10 {
		t.Fatalf("unexpected log count: %d", res.Count)
	}
}

func TestSlowDiskNonBlockingQueueDrop(t *testing.T) {
	dir := t.TempDir()
	unblock := make(chan struct{})
	firstHit := make(chan struct{}, 1)
	lg := Open(Options{
		Dir:       dir,
		QueueSize: 4,
		Build:     BuildInfo{BootID: "boot-slow", PID: 2002},
		writeHook: func(_ []byte) {
			select {
			case firstHit <- struct{}{}:
			default:
			}
			<-unblock
		},
	})

	// Push 1 event to engage writeHook, then flood bounded queue.
	lg.Info("warmup")
	<-firstHit

	start := time.Now()
	for i := 0; i < 100; i++ {
		lg.Info("burst", slog.Int("segment", i))
	}
	elapsed := time.Since(start)
	if elapsed > 200*time.Millisecond {
		close(unblock)
		t.Fatalf("non-blocking Event() took too long on slow disk: %v", elapsed)
	}
	if lg.Dropped() == 0 {
		close(unblock)
		t.Fatalf("expected dropped > 0 when bounded queue overflows on slow disk")
	}
	close(unblock)
	lg.Close(2 * time.Second)
}

func TestConcurrentLogAndCloseNoPanic(t *testing.T) {
	dir := t.TempDir()
	lg := Open(Options{
		Dir:       dir,
		QueueSize: 64,
		Build:     BuildInfo{BootID: "boot-race", PID: 3003},
	})

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				lg.Info("concurrent_evt", slog.Int("segment", id*100+i))
			}
		}(g)
	}
	time.Sleep(2 * time.Millisecond)
	lg.Close(2 * time.Second)
	lg.Close(2 * time.Second) // idempotent
	wg.Wait()

	// Post-close events must not panic and must be counted as dropped.
	before := lg.Dropped()
	lg.Error("after_close", slog.String("error_code", "internal_error"))
	if lg.Dropped() <= before {
		t.Fatalf("expected post-close event to increment Dropped()")
	}
}

func TestUnwritableDirectoryDegradesCleanly(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	lg := Open(Options{
		Dir:   blocker, // impossible to open voicekey.log inside a regular file
		Build: BuildInfo{BootID: "boot-err", PID: 4004},
	})
	lg.Info("should_degrade")
	lg.Close(2 * time.Second)
	if lg.WriteErrors() == 0 {
		t.Fatalf("expected WriteErrors() > 0 for unwritable path")
	}
}

func TestStartupCrashBaselineDeltaTruncationDedupAndUncleanExit(t *testing.T) {
	dir := t.TempDir()
	crashPath := filepath.Join(dir, CrashLogName)

	// Pre-existing historical crash before applog existed.
	hist := "SIGSEGV: segmentation violation\ngithub.com/fumayulaa/voicekey-go/internal/platform.(*darwinBackend).PasteText.deferwrap1()\n\t/src/voicekey-go/internal/platform/darwin.go:555 +0x24\n"
	if err := os.WriteFile(crashPath, []byte(hist), 0o600); err != nil {
		t.Fatalf("write hist crash: %v", err)
	}

	// Boot 1: first boot establishes baseline, does NOT false-alarm.
	lg1 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "c1", BootID: "b1", PID: 1}})
	a1 := lg1.InspectStartupCrash()
	if !a1.BaselineInit || a1.Kind != "" {
		t.Fatalf("boot 1 expected BaselineInit=true Kind='', got %+v", a1)
	}
	lg1.SyncPostRunBaseline()
	// Exercise quit intent + cancel + clean shutdown.
	lg1.RecordQuitIntent("tray_quit")
	lg1.ClearQuitIntent()
	lg1.RecordQuitIntent("ipc_quit")
	lg1.MarkCleanShutdown("fallback", 5*time.Second, 0, 0, 0)
	lg1.Close(2 * time.Second)

	// Boot 2: clean shutdown -> no anomaly. Then exit WITHOUT MarkCleanShutdown.
	lg2 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "c1", BootID: "b2", PID: 2}})
	a2 := lg2.InspectStartupCrash()
	if a2.Kind != "" {
		t.Fatalf("boot 2 after clean shutdown expected no anomaly, got %+v", a2)
	}
	lg2.SyncPostRunBaseline()
	lg2.Close(2 * time.Second)

	// Boot 3: missing clean_shutdown without new crash.log -> unclean_exit.
	lg3 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "c1", BootID: "b3", PID: 3}})
	a3 := lg3.InspectStartupCrash()
	if a3.Kind != "unclean_exit" || a3.PrevBootID != "b2" {
		t.Fatalf("boot 3 expected unclean_exit from b2, got %+v", a3)
	}
	lg3.SyncPostRunBaseline()
	lg3.Close(2 * time.Second)

	// Append a new crash while boot 3 was running.
	newCrash := "\nSIGSEGV: segmentation violation\nPC=0x1990ca4a0 sigcode=2 addr=0x10\ngithub.com/fumayulaa/voicekey-go/internal/platform.(*darwinBackend).FrontApplication.deferwrap1()\n\t/src/voicekey-go/internal/platform/darwin.go:828 +0x24\n"
	f, err := os.OpenFile(crashPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open crash.log: %v", err)
	}
	_, _ = f.WriteString(newCrash)
	_ = f.Close()

	// Boot 4: detects new crash delta BEFORE framework truncation!
	lg4 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "c1", BootID: "b4", PID: 4}})
	a4 := lg4.InspectStartupCrash()
	if a4.Kind != "previous_crash_detected" || a4.CrashSignal != "SIGSEGV" || !strings.Contains(a4.CrashFrame, "darwin.go:828") {
		t.Fatalf("boot 4 expected previous_crash_detected at darwin.go:828, got %+v", a4)
	}
	// Simulate mygo truncating >1 MiB crash.log to 0 at App.Run(), then SyncPostRunBaseline.
	if err := os.WriteFile(crashPath, nil, 0o600); err != nil {
		t.Fatalf("truncate crash.log: %v", err)
	}
	lg4.SyncPostRunBaseline()
	lg4.MarkCleanShutdown("tray_quit", time.Second, 0, 0, 0)
	lg4.Close(2 * time.Second)

	// Boot 5: truncated crash.log + clean shutdown -> NO duplicate alert!
	lg5 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "c1", BootID: "b5", PID: 5}})
	a5 := lg5.InspectStartupCrash()
	if a5.Kind != "" {
		t.Fatalf("boot 5 after clean truncation expected no duplicate alert, got %+v", a5)
	}
	lg5.SyncPostRunBaseline()
	lg5.Close(2 * time.Second)

	// Write a fresh crash into the truncated (0-byte) crash.log (smaller than boot 4's original size).
	if err := os.WriteFile(crashPath, []byte("panic: boom\ngithub.com/fumayulaa/voicekey-go/cmd/voicekey.runDesktopApp()\n\t/src/voicekey-go/cmd/voicekey/main.go:999 +0x10\n"), 0o600); err != nil {
		t.Fatalf("write fresh crash: %v", err)
	}
	lg6 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "c1", BootID: "b6", PID: 6}})
	a6 := lg6.InspectStartupCrash()
	if a6.Kind != "previous_crash_detected" || a6.CrashSignal != "panic" || !strings.Contains(a6.CrashFrame, "main.go:999") {
		t.Fatalf("boot 6 expected fresh crash after truncation, got %+v", a6)
	}
	lg6.Close(2 * time.Second)
}

func TestSensitiveSentinelsNeverLoggedOrLeaked(t *testing.T) {
	dir := t.TempDir()
	sentinels := []string{
		"SECRET_TRANSCRIPT_999",
		"SECRET_CLIPBOARD_888",
		"sk-live-secret-token-777",
		"voicekey://plugin/add?token=SECRET_DEEPLINK_666",
		"PrivateWindowTitle_555",
		"RAW_ERR_SECRET_444",
	}

	// Write a crash.log containing a secret sentinel in a panic message to ensure
	// ExtractCrashSummary & ReadLogs(--crash) strip raw panic text/strings.
	crashBody := "panic: SECRET_TRANSCRIPT_999 sk-live-secret-token-777\ngithub.com/fumayulaa/voicekey-go/internal/controller.(*Controller).StartSession()\n\t/src/voicekey-go/internal/controller/controller.go:982 +0x10\n"
	if err := os.WriteFile(filepath.Join(dir, CrashLogName), []byte(crashBody), 0o600); err != nil {
		t.Fatalf("write crash: %v", err)
	}

	lg := Open(Options{Dir: dir, Debug: true, Build: BuildInfo{Version: "1.0.7", BootID: "b-priv", PID: 9}})
	rawErr := errors.New("http request failed: https://api.example/x?token=RAW_ERR_SECRET_444")
	lg.Debug("session_commit",
		slog.String("text", sentinels[0]),
		slog.String("clipboard", sentinels[1]),
		slog.String("token", sentinels[2]),
		slog.String("deeplink", sentinels[3]),
		slog.String("window_title", sentinels[4]),
		slog.String("raw_error", sentinels[5]),
		slog.String("error_code", ClassifyError(rawErr)),
		slog.Int("char_count", 21),
	)
	lg.Close(2 * time.Second)

	logBytes, err := os.ReadFile(filepath.Join(dir, LogFileName))
	if err != nil {
		t.Fatalf("ReadFile voicekey.log: %v", err)
	}
	res, err := ReadLogs(ReadLogsOptions{Dir: dir, Lines: 50, MinLevel: "DEBUG"})
	if err != nil {
		t.Fatalf("ReadLogs: %v", err)
	}
	crashRes, err := ReadLogs(ReadLogsOptions{Dir: dir, CrashOnly: true})
	if err != nil {
		t.Fatalf("ReadLogs crash: %v", err)
	}
	resJSON, _ := json.Marshal(res)
	crashJSON, _ := json.Marshal(crashRes)
	combined := string(logBytes) + "\n" + string(resJSON) + "\n" + string(crashJSON)

	for _, s := range sentinels {
		if strings.Contains(combined, s) {
			t.Fatalf("sensitive sentinel %q leaked into logs/read output:\n%s", s, combined)
		}
	}
	if !strings.Contains(string(logBytes), `"error_code":"provider_error"`) {
		t.Fatalf("expected classified error_code in log, got:\n%s", string(logBytes))
	}
	if crashRes.Crash == nil || crashRes.Crash.LatestSignal != "panic" || !strings.Contains(crashRes.Crash.LatestFrame, "controller.go:982") {
		t.Fatalf("expected sanitized crash summary, got %+v", crashRes.Crash)
	}
}
