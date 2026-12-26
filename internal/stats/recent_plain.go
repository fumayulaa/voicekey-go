package stats

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRecentPlainLimit retains the most recent 10 recognized utterances in plain text.
	DefaultRecentPlainLimit = 10
	// RecentPlainFileName is the human-readable UTF-8 plain-text file stored in VoiceKey's dataDir.
	RecentPlainFileName = "recent_transcripts.txt"
)

// RecentPlainEntry represents one plain-text recognized utterance in the recent-10 ring.
type RecentPlainEntry struct {
	Timestamp string
	Status    string
	Text      string
}

// RecentPlainStore maintains a bounded (default 10) plain-text file of recent transcripts
// so users never lose dictated text even if focus switches, paste fails, or history logging is off.
type RecentPlainStore struct {
	path  string
	limit int
	nowFn func() time.Time

	mu      sync.RWMutex
	entries []RecentPlainEntry // newest first
}

var recentHeaderRe = regexp.MustCompile(`^#\d+\s+(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2})\s+\(([^)]*)\)\s*$`)

// OpenRecentPlain initializes a RecentPlainStore in dataDir and loads existing entries if present.
func OpenRecentPlain(dataDir string, limit int) *RecentPlainStore {
	if limit <= 0 {
		limit = DefaultRecentPlainLimit
	}
	_ = os.MkdirAll(dataDir, 0o700)
	s := &RecentPlainStore{
		path:  filepath.Join(dataDir, RecentPlainFileName),
		limit: limit,
		nowFn: time.Now,
	}
	s.loadLocked()
	return s
}

// Path returns the full filesystem path to recent_transcripts.txt.
func (s *RecentPlainStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Add records a non-empty transcript as the newest entry and atomically persists plain text to disk.
// Consecutive duplicate texts update the latest entry's timestamp and status in place.
func (s *RecentPlainStore) Add(text, status string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	label := recentStatusLabel(status)
	ts := s.nowFn().Format("2006-01-02 15:04:05")

	s.mu.Lock()
	if len(s.entries) > 0 && s.entries[0].Text == trimmed {
		s.entries[0].Timestamp = ts
		s.entries[0].Status = label
	} else {
		next := make([]RecentPlainEntry, 0, min(len(s.entries)+1, s.limit))
		next = append(next, RecentPlainEntry{
			Timestamp: ts,
			Status:    label,
			Text:      trimmed,
		})
		for _, e := range s.entries {
			if len(next) >= s.limit {
				break
			}
			next = append(next, e)
		}
		s.entries = next
	}
	content := formatRecentPlain(s.entries)
	s.mu.Unlock()

	_ = atomicWritePlainFile(s.path, []byte(content))
}

// Entries returns a copy of all retained plain-text entries (newest first).
func (s *RecentPlainStore) Entries() []RecentPlainEntry {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.entries) == 0 {
		return nil
	}
	out := make([]RecentPlainEntry, len(s.entries))
	copy(out, s.entries)
	return out
}

// Latest returns the most recent transcript text, or empty string if none.
func (s *RecentPlainStore) Latest() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.entries) == 0 {
		return ""
	}
	return s.entries[0].Text
}

// EnsureFile makes sure recent_transcripts.txt exists on disk so editors can open it cleanly.
func (s *RecentPlainStore) EnsureFile() error {
	if s == nil {
		return nil
	}
	if _, err := os.Stat(s.path); err == nil {
		return nil
	}
	s.mu.RLock()
	content := formatRecentPlain(s.entries)
	s.mu.RUnlock()
	return atomicWritePlainFile(s.path, []byte(content))
}

// Clear empties the recent-10 ring and truncates recent_transcripts.txt.
func (s *RecentPlainStore) Clear() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.entries = nil
	s.mu.Unlock()
	return atomicWritePlainFile(s.path, nil)
}

func (s *RecentPlainStore) loadLocked() {
	raw, err := os.ReadFile(s.path)
	if err != nil || len(raw) == 0 {
		return
	}
	parsed := parseRecentPlain(string(raw))
	if len(parsed) > s.limit {
		parsed = parsed[:s.limit]
	}
	s.entries = parsed
}

func recentStatusLabel(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusCommitted, "已上屏":
		return "已上屏"
	case "pending", "待确认":
		return "待确认"
	case StatusDiscarded, "已丢弃":
		return "已丢弃"
	case StatusCancelled, "已取消":
		return "已取消"
	case StatusFailed, "失败":
		return "失败"
	case "":
		return "已识别"
	default:
		return strings.TrimSpace(status)
	}
}

func formatRecentPlain(entries []RecentPlainEntry) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	for i, e := range entries {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "#%d  %s  (%s)\n%s\n", i+1, e.Timestamp, e.Status, e.Text)
	}
	return b.String()
}

func parseRecentPlain(content string) []RecentPlainEntry {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	var out []RecentPlainEntry
	var cur *RecentPlainEntry
	var body []string

	flush := func() {
		if cur == nil {
			return
		}
		// Trim trailing blank separator lines only
		for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
			body = body[:len(body)-1]
		}
		cur.Text = strings.TrimSpace(strings.Join(body, "\n"))
		if cur.Text != "" {
			out = append(out, *cur)
		}
		cur = nil
		body = nil
	}

	for _, line := range lines {
		if m := recentHeaderRe.FindStringSubmatch(line); m != nil {
			flush()
			cur = &RecentPlainEntry{
				Timestamp: m[1],
				Status:    m[2],
			}
			continue
		}
		if cur != nil {
			body = append(body, line)
		}
	}
	flush()
	return out
}

func atomicWritePlainFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, data, 0o600)
	}
	return nil
}
