package stats

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCountCharsAndWords(t *testing.T) {
	if got := CountChars("  你好世界  "); got != 4 {
		t.Fatalf("CountChars CJK = %d, want 4", got)
	}
	if got := CountWords("你好 Go world 2026"); got != 5 {
		t.Fatalf("CountWords mixed = %d, want 5", got)
	}
	if got := CountWords("don't stop"); got != 2 {
		t.Fatalf("CountWords contraction = %d, want 2", got)
	}
}

func TestStoreRecordRetentionPrivacyAndSummary(t *testing.T) {
	dir := t.TempDir()
	baseNow := time.Date(2026, 12, 26, 10, 0, 0, 0, time.Local)

	st, err := Open(dir, true, 2)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	st.nowFn = func() time.Time { return baseNow }

	// Yesterday utterance (for streak = 2)
	st.Record(UtteranceRecord{
		CreatedAtMS: baseNow.AddDate(0, 0, -1).UnixMilli(),
		LocalDate:   baseNow.AddDate(0, 0, -1).Format("2006-01-02"),
		Mode:        "single",
		Status:      StatusCommitted,
		DurationMS:  4000,
		LatencyMS:   200,
		Provider:    "doubao",
		TargetApp:   "Chrome",
		Text:        "昨天说的一句话",
	})
	// Today utterance 1
	st.Record(UtteranceRecord{
		CreatedAtMS: baseNow.UnixMilli(),
		LocalDate:   baseNow.Format("2006-01-02"),
		Mode:        "single",
		Status:      StatusCommitted,
		DurationMS:  6000,
		LatencyMS:   300,
		Provider:    "doubao",
		TargetApp:   "Chrome",
		Text:        "今天第一句测试语音",
	})
	// Today utterance 2 (triggers history compaction at limit=2)
	st.Record(UtteranceRecord{
		CreatedAtMS: baseNow.Add(time.Minute).UnixMilli(),
		LocalDate:   baseNow.Format("2006-01-02"),
		Mode:        "pick",
		Status:      StatusCommitted,
		DurationMS:  3000,
		LatencyMS:   150,
		Provider:    "qwen",
		TargetApp:   "VS Code",
		Text:        "hello world",
	})
	// Today cancelled utterance
	st.Record(UtteranceRecord{
		CreatedAtMS: baseNow.Add(2 * time.Minute).UnixMilli(),
		LocalDate:   baseNow.Format("2006-01-02"),
		Mode:        "single",
		Status:      StatusCancelled,
		DurationMS:  1200,
		Provider:    "doubao",
	})

	if err := st.Flush(context.Background()); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	recent := st.Recent(10)
	if len(recent) != 2 {
		t.Fatalf("expected history capped at 2, got %d", len(recent))
	}
	if recent[0].Status != StatusCancelled || recent[1].Text != "hello world" {
		t.Fatalf("unexpected recent order: %+v", recent)
	}

	sum := st.Summary("7d")
	if sum.StreakDays != 2 {
		t.Fatalf("expected StreakDays=2, got %d", sum.StreakDays)
	}
	if sum.Utterances != 3 || sum.Cancelled != 1 {
		t.Fatalf("expected 3 committed + 1 cancelled across 7d, got %+v", sum)
	}
	if sum.Today.Utterances != 2 || sum.Today.DurationMS != 9000 {
		t.Fatalf("unexpected today KPI: %+v", sum.Today)
	}
	if sum.Today.CharsPerMin <= 0 || sum.Today.SavedMinutes <= 0 {
		t.Fatalf("expected positive CPM and SavedMinutes, got %+v", sum.Today)
	}
	if len(sum.ByProvider) != 2 || sum.ByProvider[0].Provider != "doubao" || sum.ByProvider[0].AvgLatencyMS != 250 {
		t.Fatalf("unexpected provider breakdown: %+v", sum.ByProvider)
	}
	if len(sum.ByApp) != 2 || sum.ByApp[0].TargetApp != "Chrome" || sum.ByApp[0].Committed != 2 {
		t.Fatalf("unexpected app breakdown: %+v", sum.ByApp)
	}

	// Verify CSV export
	var buf bytes.Buffer
	if err := st.ExportCSV(&buf, 10); err != nil {
		t.Fatalf("ExportCSV failed: %v", err)
	}
	if !strings.Contains(buf.String(), "hello world") {
		t.Fatalf("expected CSV to contain recent text, got %q", buf.String())
	}

	// Close & reopen with saveText=false (privacy mode)
	if err := st.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	st2, err := Open(dir, false, 10)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer st2.Close()
	st2.nowFn = func() time.Time { return baseNow }

	st2.Record(UtteranceRecord{
		Mode:       "single",
		Status:     StatusCommitted,
		DurationMS: 2000,
		Provider:   "doubao",
		Text:       "隐私模式不保存原文",
	})
	_ = st2.Flush(context.Background())

	rec2 := st2.Recent(1)
	if len(rec2) != 1 || rec2[0].Text != "" || rec2[0].CharCount != 9 {
		t.Fatalf("privacy mode should omit Text while keeping CharCount=9, got %+v", rec2)
	}
	if err := st2.Clear(true); err != nil {
		t.Fatalf("Clear failed: %v", err)
	}
	if got := st2.Summary("all").Utterances; got != 0 {
		t.Fatalf("expected 0 utterances after Clear(true), got %d", got)
	}
}

func TestStoreConcurrentRecordClearAndCloseNoPanic(t *testing.T) {
	st, err := Open(t.TempDir(), true, 16)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				st.Record(UtteranceRecord{
					Mode:       "single",
					Status:     StatusCommitted,
					DurationMS: 500,
					Provider:   "doubao",
					Text:       "并发测试",
				})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = st.Clear(false)
	}()
	time.Sleep(2 * time.Millisecond)
	if err := st.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	wg.Wait()
}
