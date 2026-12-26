package stats

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRecentPlainStoreCapDedupAndReload(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 16, 50, 0, 0, time.Local)
	s := OpenRecentPlain(dir, DefaultRecentPlainLimit)
	s.nowFn = func() time.Time {
		now = now.Add(time.Second)
		return now
	}

	// Add 12 distinct utterances; only latest 10 should remain (newest first).
	for i := 1; i <= 12; i++ {
		s.Add(fmt.Sprintf("第%d条语音内容", i), StatusCommitted)
	}
	entries := s.Entries()
	if len(entries) != 10 {
		t.Fatalf("expected 10 entries, got %d", len(entries))
	}
	if entries[0].Text != "第12条语音内容" || entries[9].Text != "第3条语音内容" {
		t.Fatalf("unexpected ring bounds: first=%q last=%q", entries[0].Text, entries[9].Text)
	}

	// Consecutive duplicate upgrades status in place without consuming a second slot.
	s.Add("多行测试\n第二行内容", "pending")
	s.Add("多行测试\n第二行内容", StatusCommitted)
	entries = s.Entries()
	if len(entries) != 10 {
		t.Fatalf("expected still 10 entries after dedup, got %d", len(entries))
	}
	if entries[0].Text != "多行测试\n第二行内容" || entries[0].Status != "已上屏" {
		t.Fatalf("expected upgraded latest entry, got %+v", entries[0])
	}
	if entries[1].Text != "第12条语音内容" {
		t.Fatalf("expected second entry to remain 第12条语音内容, got %q", entries[1].Text)
	}

	// Verify human-readable plain text on disk and clean reload across restarts.
	raw, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatalf("read recent_transcripts.txt: %v", err)
	}
	if !strings.Contains(string(raw), "#1  2026-12-26") || !strings.Contains(string(raw), "多行测试\n第二行内容") {
		t.Fatalf("unexpected plain text format:\n%s", string(raw))
	}

	reloaded := OpenRecentPlain(dir, DefaultRecentPlainLimit)
	reEntries := reloaded.Entries()
	if len(reEntries) != 10 {
		t.Fatalf("expected 10 reloaded entries, got %d", len(reEntries))
	}
	if reEntries[0].Text != "多行测试\n第二行内容" || reEntries[0].Status != "已上屏" {
		t.Fatalf("reloaded entry mismatch: %+v", reEntries[0])
	}

	if err := reloaded.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if got := reloaded.Latest(); got != "" {
		t.Fatalf("expected empty after Clear, got %q", got)
	}
}
