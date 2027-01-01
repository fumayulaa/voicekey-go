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

func TestNormalizeErrorCodeAndFilterAttrsDefenseInDepth(t *testing.T) {
	dir := t.TempDir()
	secret := "REVIEW_FAKE_SECRET_3868"
	lg := Open(Options{Dir: dir, Debug: true, Build: BuildInfo{Version: "1.0.7", BootID: "b-errnorm", PID: 11}})

	// Simulate caller passing raw provider error directly into error_code without pre-classifying.
	lg.Info("utterance_done",
		slog.String("provider", "doubao"),
		slog.String("error_code", "upstream failed https://api.example/ws?token="+secret),
	)
	// Known safe error codes must pass through unchanged.
	lg.Info("utterance_done",
		slog.String("provider", "doubao"),
		slog.String("error_code", "empty_transcript"),
	)
	lg.Info("utterance_done",
		slog.String("provider", "qwen"),
		slog.String("error_code", "totally-unrecognized-raw-detail-"+secret),
	)
	lg.Close(2 * time.Second)

	diskBytes, err := os.ReadFile(filepath.Join(dir, LogFileName))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	res, err := ReadLogs(ReadLogsOptions{Dir: dir, Lines: 50})
	if err != nil {
		t.Fatalf("ReadLogs: %v", err)
	}
	offlineBytes, _ := json.Marshal(res)
	combined := string(diskBytes) + "\n" + string(offlineBytes)
	if strings.Contains(combined, secret) {
		t.Fatalf("raw error secret leaked into disk or offline logs:\n%s", combined)
	}
	if !strings.Contains(string(diskBytes), `"error_code":"empty_transcript"`) {
		t.Fatalf("expected known error_code preserved, got:\n%s", string(diskBytes))
	}
	if !strings.Contains(string(diskBytes), `"error_code":"provider_error"`) {
		t.Fatalf("expected unknown raw error mapped to provider_error, got:\n%s", string(diskBytes))
	}
}

func TestExtractCrashSummarySkipsPanicMessageRepoPathAndRejectsQueryStrings(t *testing.T) {
	dir := t.TempDir()
	secret := "REVIEW_FAKE_SECRET_3868"
	crashPath := filepath.Join(dir, CrashLogName)

	// Boot 1 establishes empty baseline.
	lg1 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-pan1", PID: 1}})
	lg1.InspectStartupCrash()
	lg1.SyncPostRunBaseline()
	lg1.Close(2 * time.Second)

	// Counterexample from review: panic message itself contains repo path + query token!
	crashWithSecretPanic := "panic: open github.com/fumayulaa/voicekey-go/doc?token=" + secret + "\n\n" +
		"goroutine 1 [running]:\n" +
		"github.com/fumayulaa/voicekey-go/internal/platform.(*darwinBackend).PasteText(0x1, {0x2, 0x3})\n" +
		"\t/src/voicekey-go/internal/platform/darwin.go:555 +0x24\n"
	if err := os.WriteFile(crashPath, []byte(crashWithSecretPanic), 0o600); err != nil {
		t.Fatalf("write crash: %v", err)
	}

	lg2 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-pan2", PID: 2}})
	anom := lg2.InspectStartupCrash()
	if anom.Kind != "previous_crash_detected" || anom.CrashSignal != "panic" {
		t.Fatalf("expected panic crash detected, got %+v", anom)
	}
	wantFrame := "internal/platform.(*darwinBackend).PasteText @ internal/platform/darwin.go:555"
	if anom.CrashFrame != wantFrame {
		t.Fatalf("expected clean stack frame %q, got %q", wantFrame, anom.CrashFrame)
	}
	lg2.Error("previous_crash_detected",
		slog.String("crash_signal", anom.CrashSignal),
		slog.String("crash_frame", anom.CrashFrame),
	)
	lg2.Close(2 * time.Second)

	stateBytes, _ := os.ReadFile(filepath.Join(dir, StateFileName))
	logBytes, _ := os.ReadFile(filepath.Join(dir, LogFileName))
	crashRes, err := ReadLogs(ReadLogsOptions{Dir: dir, CrashOnly: true})
	if err != nil {
		t.Fatalf("ReadLogs --crash: %v", err)
	}
	crashJSON, _ := json.Marshal(crashRes)
	all := string(stateBytes) + "\n" + string(logBytes) + "\n" + string(crashJSON)
	if strings.Contains(all, secret) || strings.Contains(all, "?token=") {
		t.Fatalf("panic message secret leaked into state/log/crash summary:\n%s", all)
	}

	// Malformed panic with repo-looking query string and NO valid stack must yield empty frame.
	sig, frame := ExtractCrashSummary([]byte("panic: open github.com/fumayulaa/voicekey-go/doc?token=" + secret + "\nnot a valid stack line\n"))
	if sig != "panic" || frame != "" {
		t.Fatalf("expected sig=panic frame='', got sig=%q frame=%q", sig, frame)
	}
}

func TestLargeCrashDumpOver64KiBAndMultiCrash(t *testing.T) {
	dir := t.TempDir()
	crashPath := filepath.Join(dir, CrashLogName)

	// Boot 1 establishes empty baseline.
	lg1 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-big1", PID: 1}})
	lg1.InspectStartupCrash()
	lg1.SyncPostRunBaseline()
	lg1.Close(2 * time.Second)

	// Build a single SIGSEGV followed by 5,000 trailing goroutine lines (>250 KiB).
	var b strings.Builder
	b.WriteString("SIGSEGV: segmentation violation\n")
	b.WriteString("PC=0x1990ca4a0 m=11 sigcode=2 addr=0x10\n\n")
	b.WriteString("goroutine 21 [syscall]:\n")
	b.WriteString("github.com/fumayulaa/voicekey-go/internal/platform.(*darwinBackend).FrontApplication.deferwrap1()\n")
	b.WriteString("\t/src/voicekey-go/internal/platform/darwin.go:828 +0x24\n\n")
	for i := 0; i < 5000; i++ {
		b.WriteString("goroutine 99 [chan receive]:\n")
		b.WriteString("runtime.gopark(0x0, 0x0, 0x0, 0x0, 0x0)\n")
		b.WriteString("\t/usr/local/go/src/runtime/proc.go:400 +0x100\n")
	}
	if b.Len() <= int(maxCrashReadBytes)*3 {
		t.Fatalf("expected >192 KiB test dump, got %d", b.Len())
	}
	if err := os.WriteFile(crashPath, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write large crash: %v", err)
	}

	lg2 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-big2", PID: 2}})
	a2 := lg2.InspectStartupCrash()
	if a2.Kind != "previous_crash_detected" || a2.CrashSignal != "SIGSEGV" || !strings.Contains(a2.CrashFrame, "darwin.go:828") {
		t.Fatalf("large crash dump lost signal/frame on startup: %+v", a2)
	}
	lg2.SyncPostRunBaseline()
	lg2.Close(2 * time.Second)

	off1, err := ReadLogs(ReadLogsOptions{Dir: dir, CrashOnly: true})
	if err != nil {
		t.Fatalf("ReadLogs --crash: %v", err)
	}
	if off1.Crash == nil || off1.Crash.CrashCount != 1 || off1.Crash.LatestSignal != "SIGSEGV" || !strings.Contains(off1.Crash.LatestFrame, "darwin.go:828") {
		t.Fatalf("offline ReadLogs lost large crash summary: %+v", off1.Crash)
	}

	// Append a second large crash (panic at PasteText:555 + 2000 trailing lines).
	var b2 strings.Builder
	b2.WriteString("\npanic: second crash\n\ngoroutine 7 [running]:\n")
	b2.WriteString("github.com/fumayulaa/voicekey-go/internal/platform.(*darwinBackend).PasteText(0x1)\n")
	b2.WriteString("\t/src/voicekey-go/internal/platform/darwin.go:555 +0x24\n")
	for i := 0; i < 2000; i++ {
		b2.WriteString("runtime.gopark(0x0, 0x0, 0x0, 0x0, 0x0)\n")
	}
	f, err := os.OpenFile(crashPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open crash append: %v", err)
	}
	_, _ = f.WriteString(b2.String())
	_ = f.Close()

	lg3 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-big3", PID: 3}})
	a3 := lg3.InspectStartupCrash()
	if a3.Kind != "previous_crash_detected" || a3.CrashSignal != "panic" || !strings.Contains(a3.CrashFrame, "darwin.go:555") {
		t.Fatalf("second large crash not extracted accurately: %+v", a3)
	}
	lg3.Close(2 * time.Second)

	off2, err := ReadLogs(ReadLogsOptions{Dir: dir, CrashOnly: true})
	if err != nil {
		t.Fatalf("ReadLogs --crash #2: %v", err)
	}
	if off2.Crash == nil || off2.Crash.CrashCount != 2 || off2.Crash.LatestSignal != "panic" || !strings.Contains(off2.Crash.LatestFrame, "darwin.go:555") {
		t.Fatalf("multi-crash offline summary mismatch: %+v", off2.Crash)
	}
}

func TestExtractCrashSummaryMultiLinePanicContinuationNoLeak(t *testing.T) {
	secret := "REVIEW_FAKE_SECRET_3868"

	// Case 1: Go runtime indents multi-line panic continuation lines with '\t'.
	// Without a paired column-0 voicekey-go function line, it must NEVER be treated as a stack frame.
	noStack := "panic: failed to open source\n\t/src/voicekey-go/" + secret + ".go:42\n"
	sig1, frame1 := ExtractCrashSummary([]byte(noStack))
	if sig1 != "panic" || frame1 != "" {
		t.Fatalf("multi-line panic continuation leaked as frame: sig=%q frame=%q", sig1, frame1)
	}

	// Case 2: Multi-line panic continuation followed by a real Go stack must skip the continuation
	// and extract only the real paired stack frame.
	withRealStack := noStack + "\ngoroutine 1 [running]:\n" +
		"github.com/fumayulaa/voicekey-go/internal/platform.(*darwinBackend).PasteText(0x1)\n" +
		"\t/src/voicekey-go/internal/platform/darwin.go:555 +0x24\n"
	sig2, frame2 := ExtractCrashSummary([]byte(withRealStack))
	want := "internal/platform.(*darwinBackend).PasteText @ internal/platform/darwin.go:555"
	if sig2 != "panic" || frame2 != want {
		t.Fatalf("expected sig=panic frame=%q, got sig=%q frame=%q", want, sig2, frame2)
	}
	if strings.Contains(frame2, secret) {
		t.Fatalf("secret leaked into frame: %q", frame2)
	}
}

func TestNewCrashClearsStaleFrameWhenUnmatched(t *testing.T) {
	dir := t.TempDir()
	crashPath := filepath.Join(dir, CrashLogName)

	// Boot 1: empty baseline.
	lg1 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-stale1", PID: 1}})
	lg1.InspectStartupCrash()
	lg1.SyncPostRunBaseline()
	lg1.Close(2 * time.Second)

	// Crash 1: SIGSEGV with a valid PasteText frame.
	c1 := "SIGSEGV: segmentation violation\n\ngoroutine 1 [syscall]:\n" +
		"github.com/fumayulaa/voicekey-go/internal/platform.(*darwinBackend).PasteText(0x1)\n" +
		"\t/src/voicekey-go/internal/platform/darwin.go:555 +0x24\n"
	if err := os.WriteFile(crashPath, []byte(c1), 0o600); err != nil {
		t.Fatalf("write c1: %v", err)
	}

	// Boot 2 records SIGSEGV + PasteText frame in runtime_state.json.
	lg2 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-stale2", PID: 2}})
	a2 := lg2.InspectStartupCrash()
	if a2.CrashSignal != "SIGSEGV" || !strings.Contains(a2.CrashFrame, "darwin.go:555") {
		t.Fatalf("boot 2 expected SIGSEGV PasteText frame, got %+v", a2)
	}
	lg2.SyncPostRunBaseline()
	lg2.Close(2 * time.Second)

	// Crash 2: panic with only main.main (no voicekey-go paired stack frame).
	c2 := "\npanic: out of memory\n\ngoroutine 1 [running]:\nmain.main()\n\t/tmp/other/main.go:10 +0x10\n"
	f, err := os.OpenFile(crashPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("append c2: %v", err)
	}
	_, _ = f.WriteString(c2)
	_ = f.Close()

	// Boot 3 must record panic with EMPTY frame (must NOT carry over stale PasteText frame!).
	lg3 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", BootID: "b-stale3", PID: 3}})
	a3 := lg3.InspectStartupCrash()
	if a3.Kind != "previous_crash_detected" || a3.CrashSignal != "panic" || a3.CrashFrame != "" {
		t.Fatalf("boot 3 expected panic with empty frame, got %+v", a3)
	}
	lg3.Close(2 * time.Second)

	// Both runtime_state.json and offline ReadLogs(--crash) must reflect panic + empty frame.
	off, err := ReadLogs(ReadLogsOptions{Dir: dir, CrashOnly: true})
	if err != nil {
		t.Fatalf("ReadLogs --crash: %v", err)
	}
	if off.Crash == nil || off.Crash.LatestSignal != "panic" || off.Crash.LatestFrame != "" {
		t.Fatalf("offline crash summary carried over stale frame: %+v", off.Crash)
	}
	st, ok := loadRuntimeState(filepath.Join(dir, StateFileName))
	if !ok || st.LastCrashSignal != "panic" || st.LastCrashFrame != "" {
		t.Fatalf("runtime_state.json carried over stale frame: %+v", st)
	}
}


func TestNormalizeErrorCodeChineseAndSessionEnding(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"目标窗口已切换，请确认粘贴", "focus_changed"},
		{"焦点变更待确认", "focus_changed"},
		{"未检测到语音输入", "empty_transcript"},
		{"剪贴板写入失败", "clipboard_error"},
		{"缺少辅助功能权限", "permission_denied"},
		{"操作超时", "timeout"},
		{"用户取消听写", "canceled"},
	}
	for _, tc := range cases {
		if got := NormalizeErrorCode(tc.in); got != tc.want {
			t.Fatalf("NormalizeErrorCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	dir := t.TempDir()
	lg1 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "test", BootID: "boot-se-1", PID: 101}})
	_ = lg1.InspectStartupCrash()
	lg1.SyncPostRunBaseline()
	lg1.RecordQuitIntent("session_ending")
	lg1.Close(2 * time.Second)

	lg2 := Open(Options{Dir: dir, Build: BuildInfo{Version: "1.0.7", Commit: "test", BootID: "boot-se-2", PID: 102}})
	defer lg2.Close(2 * time.Second)
	anom := lg2.InspectStartupCrash()
	if anom.Kind != "" {
		t.Fatalf("expected no unclean_exit anomaly after session_ending quit intent, got %+v", anom)
	}
}
