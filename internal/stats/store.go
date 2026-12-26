package stats

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultHistoryLimit matches OpenLess's bounded text history retention.
	DefaultHistoryLimit = 200
	// ActivityRetentionDays keeps ~2 years of uncapped daily rollups.
	ActivityRetentionDays = 731
	// DefaultBaselineCPM is the baseline manual typing speed (chars/min) for time-saved estimates.
	DefaultBaselineCPM = 45.0
	// DefaultBaselineWPM is the baseline manual typing speed (words/min) for time-saved estimates.
	DefaultBaselineWPM = 40.0

	historyFileName = "utterances.jsonl"
	statsFileName   = "stats.json"
	writeQueueCap   = 256
)

// Status values for UtteranceRecord.Status.
const (
	StatusCommitted = "committed"
	StatusCancelled = "cancelled"
	StatusDiscarded = "discarded"
	StatusFailed    = "failed"
)

// UtteranceRecord logs one dictation utterance (OpenLess-inspired hybrid schema).
type UtteranceRecord struct {
	ID          string `json:"id"`
	CreatedAtMS int64  `json:"created_at_ms"`
	LocalDate   string `json:"local_date"` // YYYY-MM-DD in local time
	Mode        string `json:"mode"`       // single | pick | compare
	Status      string `json:"status"`     // committed | cancelled | discarded | failed
	ErrorCode   string `json:"error_code,omitempty"`
	DurationMS  int64  `json:"duration_ms"`
	LatencyMS   int64  `json:"latency_ms,omitempty"`
	Provider    string `json:"provider,omitempty"`
	TargetApp   string `json:"target_app,omitempty"`
	CharCount   int    `json:"char_count"`
	WordCount   int    `json:"word_count"`
	Text        string `json:"text,omitempty"`
}

// DailyStat holds uncapped per-day aggregated counts (text-free, survives history pruning).
type DailyStat struct {
	Date       string `json:"date"` // YYYY-MM-DD
	Committed  int    `json:"committed"`
	Cancelled  int    `json:"cancelled"`
	Discarded  int    `json:"discarded"`
	Failed     int    `json:"failed"`
	Chars      int    `json:"chars"`
	Words      int    `json:"words"`
	DurationMS int64  `json:"duration_ms"`
}

// ProviderStat holds per-provider aggregated counts and latency totals.
type ProviderStat struct {
	Provider       string  `json:"provider"`
	Committed      int     `json:"committed"`
	Failed         int     `json:"failed"`
	Chars          int     `json:"chars"`
	DurationMS     int64   `json:"duration_ms"`
	TotalLatencyMS int64   `json:"total_latency_ms"`
	LatencySamples int     `json:"latency_samples"`
	AvgLatencyMS   int64   `json:"avg_latency_ms,omitempty"`
	Share          float64 `json:"share,omitempty"`
}

// AppStat holds per-target-application aggregated counts.
type AppStat struct {
	TargetApp string `json:"target_app"`
	Committed int    `json:"committed"`
	Chars     int    `json:"chars"`
}

// TodayKPI summarizes today's dictation activity in local time.
type TodayKPI struct {
	Date          string  `json:"date"`
	Utterances    int     `json:"utterances"`
	Chars         int     `json:"chars"`
	Words         int     `json:"words"`
	DurationMS    int64   `json:"duration_ms"`
	AvgDurationMS int64   `json:"avg_duration_ms"`
	CharsPerMin   float64 `json:"chars_per_min"`
	WordsPerMin   float64 `json:"words_per_min"`
	SavedMinutes  float64 `json:"saved_minutes"`
}

// StatsSummary is the complete KPI & breakdown snapshot returned to UI and CLI/IPC.
type StatsSummary struct {
	Period          string         `json:"period"` // today | 7d | 30d | all
	Today           TodayKPI       `json:"today"`
	Utterances      int            `json:"utterances"`
	Cancelled       int            `json:"cancelled"`
	Discarded       int            `json:"discarded"`
	Failed          int            `json:"failed"`
	ReliabilityRate float64        `json:"reliability_rate"`
	Chars           int            `json:"chars"`
	Words           int            `json:"words"`
	DurationMS      int64          `json:"duration_ms"`
	CharsPerMin     float64        `json:"chars_per_min"`
	WordsPerMin     float64        `json:"words_per_min"`
	SavedMinutes    float64        `json:"saved_minutes"`
	StreakDays      int            `json:"streak_days"`
	DailySeries     []DailyStat    `json:"daily_series"`
	ByProvider      []ProviderStat `json:"by_provider"`
	ByApp           []AppStat      `json:"by_app"`
	RetainedHistory int            `json:"retained_history"`
	DroppedOrFailed uint64         `json:"dropped_or_failed"`
}

type persistedStats struct {
	Version   int                     `json:"version"`
	Daily     map[string]*DailyStat   `json:"daily"`
	Providers map[string]*ProviderStat `json:"providers"`
	Apps      map[string]*AppStat     `json:"apps"`
}

type writeMsg struct {
	rec        UtteranceRecord
	flush      chan struct{}
	clear      bool
	clearStats bool
	clearErr   chan error
}

// Store persists per-utterance logs (utterances.jsonl) and uncapped daily/provider/app
// rollups (stats.json) asynchronously without blocking the hotkey/paste hot path.
type Store struct {
	dataDir string

	mu           sync.RWMutex
	saveText     bool
	historyLimit int
	nowFn        func() time.Time
	history      []UtteranceRecord // chronological (oldest -> newest)
	stats        persistedStats

	sendMu          sync.RWMutex
	closed          bool
	writeCh         chan writeMsg
	doneCh          chan struct{}
	closeOnce       sync.Once
	droppedOrFailed atomic.Uint64
}

// Open initializes a Store rooted at dataDir and loads existing history & rollups.
func Open(dataDir string, saveText bool, historyLimit int) (*Store, error) {
	if historyLimit <= 0 {
		historyLimit = DefaultHistoryLimit
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("stats: create data dir: %w", err)
	}
	s := &Store{
		dataDir:      dataDir,
		saveText:     saveText,
		historyLimit: historyLimit,
		nowFn:        time.Now,
		stats: persistedStats{
			Version:   1,
			Daily:     make(map[string]*DailyStat),
			Providers: make(map[string]*ProviderStat),
			Apps:      make(map[string]*AppStat),
		},
		writeCh: make(chan writeMsg, writeQueueCap),
		doneCh:  make(chan struct{}),
	}
	s.loadFromDisk()
	go s.writerLoop()
	return s, nil
}

// SetOptions updates text-saving privacy mode and history retention cap at runtime.
func (s *Store) SetOptions(saveText bool, historyLimit int) {
	if historyLimit <= 0 {
		historyLimit = DefaultHistoryLimit
	}
	s.mu.Lock()
	s.saveText = saveText
	s.historyLimit = historyLimit
	s.mu.Unlock()
}

// Record enqueues one utterance record for asynchronous persistence. Never blocks.
func (s *Store) Record(rec UtteranceRecord) {
	if s == nil {
		return
	}
	s.mu.RLock()
	now := s.nowFn()
	saveText := s.saveText
	s.mu.RUnlock()

	if rec.ID == "" {
		rec.ID = newRecordID()
	}
	if rec.CreatedAtMS <= 0 {
		rec.CreatedAtMS = now.UnixMilli()
	}
	if rec.LocalDate == "" {
		rec.LocalDate = time.UnixMilli(rec.CreatedAtMS).In(now.Location()).Format("2006-01-02")
	}
	if rec.Status == "" {
		rec.Status = StatusCommitted
	}
	if rec.DurationMS < 0 {
		rec.DurationMS = 0
	}
	if rec.LatencyMS < 0 {
		rec.LatencyMS = 0
	}
	trimmed := strings.TrimSpace(rec.Text)
	if rec.CharCount == 0 && trimmed != "" {
		rec.CharCount = CountChars(trimmed)
	}
	if rec.WordCount == 0 && trimmed != "" {
		rec.WordCount = CountWords(trimmed)
	}
	if !saveText {
		rec.Text = ""
	}

	s.sendMu.RLock()
	if !s.closed {
		select {
		case s.writeCh <- writeMsg{rec: rec}:
		default:
			s.droppedOrFailed.Add(1)
		}
	}
	s.sendMu.RUnlock()
}

// Flush waits until all previously enqueued records have been processed and flushed.
func (s *Store) Flush(ctx context.Context) error {
	if s == nil {
		return nil
	}
	ch := make(chan struct{})
	s.sendMu.RLock()
	if s.closed {
		s.sendMu.RUnlock()
		return nil
	}
	select {
	case s.writeCh <- writeMsg{flush: ch}:
		s.sendMu.RUnlock()
	case <-s.doneCh:
		s.sendMu.RUnlock()
		return nil
	case <-ctx.Done():
		s.sendMu.RUnlock()
		return ctx.Err()
	}
	select {
	case <-ch:
		return nil
	case <-s.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close drains pending writes and shuts down the background writer goroutine.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.sendMu.Lock()
		s.closed = true
		close(s.writeCh)
		s.sendMu.Unlock()
		<-s.doneCh
	})
	return nil
}

func (s *Store) writerLoop() {
	defer close(s.doneCh)
	for msg := range s.writeCh {
		if msg.flush != nil {
			close(msg.flush)
			continue
		}
		if msg.clear {
			msg.clearErr <- s.clearOnWriter(msg.clearStats)
			continue
		}
		if err := s.applyAndPersist(msg.rec); err != nil {
			s.droppedOrFailed.Add(1)
		}
	}
}

func (s *Store) applyAndPersist(rec UtteranceRecord) error {
	s.mu.Lock()
	limit := s.historyLimit
	if limit <= 0 {
		limit = DefaultHistoryLimit
	}
	s.history = append(s.history, rec)
	needsCompact := false
	if len(s.history) > limit {
		s.history = append([]UtteranceRecord(nil), s.history[len(s.history)-limit:]...)
		needsCompact = true
	}

	s.updateRollupsLocked(rec)
	s.pruneDailyLocked()

	historySnapshot := append([]UtteranceRecord(nil), s.history...)
	statsSnapshot := clonePersistedStats(s.stats)
	s.mu.Unlock()

	histPath := filepath.Join(s.dataDir, historyFileName)
	var firstErr error
	if needsCompact {
		if err := rewriteJSONLAtomic(histPath, historySnapshot); err != nil {
			firstErr = err
		}
	} else {
		if err := appendJSONL(histPath, rec); err != nil {
			firstErr = err
		}
	}
	if err := writeJSONAtomic(filepath.Join(s.dataDir, statsFileName), statsSnapshot); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (s *Store) updateRollupsLocked(rec UtteranceRecord) {
	ds, ok := s.stats.Daily[rec.LocalDate]
	if !ok {
		ds = &DailyStat{Date: rec.LocalDate}
		s.stats.Daily[rec.LocalDate] = ds
	}
	switch rec.Status {
	case StatusCommitted:
		ds.Committed++
		ds.Chars += rec.CharCount
		ds.Words += rec.WordCount
		ds.DurationMS += rec.DurationMS
	case StatusCancelled:
		ds.Cancelled++
	case StatusDiscarded:
		ds.Discarded++
	case StatusFailed:
		ds.Failed++
	}

	if prov := strings.TrimSpace(rec.Provider); prov != "" {
		ps, ok := s.stats.Providers[prov]
		if !ok {
			ps = &ProviderStat{Provider: prov}
			s.stats.Providers[prov] = ps
		}
		if rec.Status == StatusCommitted {
			ps.Committed++
			ps.Chars += rec.CharCount
			ps.DurationMS += rec.DurationMS
			if rec.LatencyMS > 0 {
				ps.TotalLatencyMS += rec.LatencyMS
				ps.LatencySamples++
			}
		} else if rec.Status == StatusFailed {
			ps.Failed++
		}
	}

	if app := strings.TrimSpace(rec.TargetApp); app != "" && rec.Status == StatusCommitted {
		as, ok := s.stats.Apps[app]
		if !ok {
			as = &AppStat{TargetApp: app}
			s.stats.Apps[app] = as
		}
		as.Committed++
		as.Chars += rec.CharCount
	}
}

func (s *Store) pruneDailyLocked() {
	if len(s.stats.Daily) <= ActivityRetentionDays {
		return
	}
	dates := make([]string, 0, len(s.stats.Daily))
	for d := range s.stats.Daily {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	drop := len(dates) - ActivityRetentionDays
	for i := 0; i < drop; i++ {
		delete(s.stats.Daily, dates[i])
	}
}

// Recent returns up to limit utterances in newest-first order.
func (s *Store) Recent(limit int) []UtteranceRecord {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	n := len(s.history)
	if n == 0 {
		return nil
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]UtteranceRecord, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, s.history[i])
	}
	return out
}

// Clear removes stored utterance history (and optionally all aggregated stats).
// Routed through writerLoop so disk mutations never race with concurrent Record() calls.
func (s *Store) Clear(clearStats bool) error {
	if s == nil {
		return nil
	}
	errCh := make(chan error, 1)
	s.sendMu.RLock()
	if s.closed {
		s.sendMu.RUnlock()
		return s.clearOnWriter(clearStats)
	}
	select {
	case s.writeCh <- writeMsg{clear: true, clearStats: clearStats, clearErr: errCh}:
		s.sendMu.RUnlock()
	case <-s.doneCh:
		s.sendMu.RUnlock()
		return s.clearOnWriter(clearStats)
	}
	select {
	case err := <-errCh:
		return err
	case <-s.doneCh:
		return nil
	}
}

func (s *Store) clearOnWriter(clearStats bool) error {
	s.mu.Lock()
	s.history = nil
	if clearStats {
		s.stats = persistedStats{
			Version:   1,
			Daily:     make(map[string]*DailyStat),
			Providers: make(map[string]*ProviderStat),
			Apps:      make(map[string]*AppStat),
		}
	}
	statsSnapshot := clonePersistedStats(s.stats)
	s.mu.Unlock()

	histPath := filepath.Join(s.dataDir, historyFileName)
	if err := os.Remove(histPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	if clearStats {
		return writeJSONAtomic(filepath.Join(s.dataDir, statsFileName), statsSnapshot)
	}
	return nil
}

// Summary computes KPIs, period daily series, streak, and provider/app breakdowns.
// Supported periods: "today", "7d", "30d", "all". Defaults to "7d".
func (s *Store) Summary(period string) StatsSummary {
	if s == nil {
		return StatsSummary{Period: "7d"}
	}
	norm := strings.ToLower(strings.TrimSpace(period))
	switch norm {
	case "today", "7d", "30d", "all":
	default:
		norm = "7d"
	}

	s.mu.RLock()
	now := s.nowFn()
	todayStr := now.Format("2006-01-02")
	retained := len(s.history)

	var today DailyStat
	if d, ok := s.stats.Daily[todayStr]; ok {
		today = *d
	} else {
		today.Date = todayStr
	}

	// Build zero-filled daily series for bounded periods or sorted series for "all".
	var series []DailyStat
	switch norm {
	case "today":
		series = []DailyStat{today}
	case "7d", "30d":
		days := 7
		if norm == "30d" {
			days = 30
		}
		series = make([]DailyStat, 0, days)
		for i := days - 1; i >= 0; i-- {
			dStr := now.AddDate(0, 0, -i).Format("2006-01-02")
			if d, ok := s.stats.Daily[dStr]; ok {
				series = append(series, *d)
			} else {
				series = append(series, DailyStat{Date: dStr})
			}
		}
	case "all":
		dates := make([]string, 0, len(s.stats.Daily))
		for d := range s.stats.Daily {
			dates = append(dates, d)
		}
		sort.Strings(dates)
		series = make([]DailyStat, 0, len(dates))
		for _, d := range dates {
			series = append(series, *s.stats.Daily[d])
		}
	}

	// Compute streak days (consecutive active days with committed > 0 ending today or yesterday).
	streak := computeStreakLocked(s.stats.Daily, now)

	// Provider breakdown.
	byProv := make([]ProviderStat, 0, len(s.stats.Providers))
	totalProvCalls := 0
	for _, ps := range s.stats.Providers {
		cp := *ps
		if cp.LatencySamples > 0 {
			cp.AvgLatencyMS = cp.TotalLatencyMS / int64(cp.LatencySamples)
		}
		totalProvCalls += cp.Committed + cp.Failed
		byProv = append(byProv, cp)
	}
	if totalProvCalls > 0 {
		for i := range byProv {
			byProv[i].Share = float64(byProv[i].Committed+byProv[i].Failed) / float64(totalProvCalls)
		}
	}
	sort.Slice(byProv, func(i, j int) bool {
		if byProv[i].Committed != byProv[j].Committed {
			return byProv[i].Committed > byProv[j].Committed
		}
		return byProv[i].Provider < byProv[j].Provider
	})

	// App breakdown.
	byApp := make([]AppStat, 0, len(s.stats.Apps))
	for _, as := range s.stats.Apps {
		byApp = append(byApp, *as)
	}
	sort.Slice(byApp, func(i, j int) bool {
		if byApp[i].Committed != byApp[j].Committed {
			return byApp[i].Committed > byApp[j].Committed
		}
		return byApp[i].TargetApp < byApp[j].TargetApp
	})
	s.mu.RUnlock()

	var totalU, totalCan, totalDis, totalFail, totalChars, totalWords int
	var totalDurMS int64
	for _, d := range series {
		totalU += d.Committed
		totalCan += d.Cancelled
		totalDis += d.Discarded
		totalFail += d.Failed
		totalChars += d.Chars
		totalWords += d.Words
		totalDurMS += d.DurationMS
	}

	var rel float64
	if denom := totalU + totalCan + totalDis + totalFail; denom > 0 {
		rel = float64(totalU) / float64(denom)
	}

	todayKPI := TodayKPI{
		Date:         todayStr,
		Utterances:   today.Committed,
		Chars:        today.Chars,
		Words:        today.Words,
		DurationMS:   today.DurationMS,
		CharsPerMin:  calcRatePerMin(today.Chars, today.DurationMS),
		WordsPerMin:  calcRatePerMin(today.Words, today.DurationMS),
		SavedMinutes: calcSavedMinutes(today.Chars, today.DurationMS),
	}
	if today.Committed > 0 {
		todayKPI.AvgDurationMS = today.DurationMS / int64(today.Committed)
	}

	return StatsSummary{
		Period:          norm,
		Today:           todayKPI,
		Utterances:      totalU,
		Cancelled:       totalCan,
		Discarded:       totalDis,
		Failed:          totalFail,
		ReliabilityRate: rel,
		Chars:           totalChars,
		Words:           totalWords,
		DurationMS:      totalDurMS,
		CharsPerMin:     calcRatePerMin(totalChars, totalDurMS),
		WordsPerMin:     calcRatePerMin(totalWords, totalDurMS),
		SavedMinutes:    calcSavedMinutes(totalChars, totalDurMS),
		StreakDays:      streak,
		DailySeries:     series,
		ByProvider:      byProv,
		ByApp:           byApp,
		RetainedHistory: retained,
		DroppedOrFailed: s.droppedOrFailed.Load(),
	}
}

// ExportCSV writes recent utterances (newest-first) as UTF-8 CSV.
func (s *Store) ExportCSV(w io.Writer, limit int) error {
	rows := s.Recent(limit)
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"id", "created_at_ms", "local_date", "mode", "status", "provider", "target_app", "duration_ms", "latency_ms", "char_count", "word_count", "error_code", "text"}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := cw.Write([]string{
			r.ID,
			strconv.FormatInt(r.CreatedAtMS, 10),
			r.LocalDate,
			r.Mode,
			r.Status,
			r.Provider,
			r.TargetApp,
			strconv.FormatInt(r.DurationMS, 10),
			strconv.FormatInt(r.LatencyMS, 10),
			strconv.Itoa(r.CharCount),
			strconv.Itoa(r.WordCount),
			r.ErrorCode,
			r.Text,
		}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// CountChars counts Unicode code points after trimming leading/trailing whitespace.
func CountChars(text string) int {
	return utf8.RuneCountInString(strings.TrimSpace(text))
}

// CountWords counts mixed CJK + Latin words: each CJK ideograph/kana/hangul rune counts
// as 1 word, and contiguous non-CJK alphanumeric runs count as 1 word each.
func CountWords(text string) int {
	words := 0
	inLatinWord := false
	for _, r := range text {
		if isCJKRune(r) {
			if inLatinWord {
				words++
				inLatinWord = false
			}
			words++
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' {
			inLatinWord = true
		} else if inLatinWord {
			words++
			inLatinWord = false
		}
	}
	if inLatinWord {
		words++
	}
	return words
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

func calcRatePerMin(count int, durationMS int64) float64 {
	if count <= 0 || durationMS <= 0 {
		return 0
	}
	return float64(count) / (float64(durationMS) / 60000.0)
}

func calcSavedMinutes(chars int, durationMS int64) float64 {
	if chars <= 0 {
		return 0
	}
	typingMin := float64(chars) / DefaultBaselineCPM
	speakingMin := float64(durationMS) / 60000.0
	if typingMin <= speakingMin {
		return 0
	}
	return typingMin - speakingMin
}

func computeStreakLocked(daily map[string]*DailyStat, now time.Time) int {
	start := now
	todayKey := now.Format("2006-01-02")
	if d, ok := daily[todayKey]; !ok || d.Committed == 0 {
		start = now.AddDate(0, 0, -1)
	}
	streak := 0
	for i := 0; i < ActivityRetentionDays; i++ {
		key := start.AddDate(0, 0, -i).Format("2006-01-02")
		if d, ok := daily[key]; ok && d.Committed > 0 {
			streak++
		} else {
			break
		}
	}
	return streak
}

func (s *Store) loadFromDisk() {
	statsPath := filepath.Join(s.dataDir, statsFileName)
	if raw, err := os.ReadFile(statsPath); err == nil && len(raw) > 0 {
		var ps persistedStats
		if err := json.Unmarshal(raw, &ps); err == nil {
			if ps.Daily == nil {
				ps.Daily = make(map[string]*DailyStat)
			}
			if ps.Providers == nil {
				ps.Providers = make(map[string]*ProviderStat)
			}
			if ps.Apps == nil {
				ps.Apps = make(map[string]*AppStat)
			}
			s.stats = ps
		}
	}

	histPath := filepath.Join(s.dataDir, historyFileName)
	f, err := os.Open(histPath)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec UtteranceRecord
		if err := json.Unmarshal([]byte(line), &rec); err == nil {
			s.history = append(s.history, rec)
		}
	}
	if s.historyLimit > 0 && len(s.history) > s.historyLimit {
		s.history = append([]UtteranceRecord(nil), s.history[len(s.history)-s.historyLimit:]...)
	}
}

func clonePersistedStats(in persistedStats) persistedStats {
	out := persistedStats{
		Version:   in.Version,
		Daily:     make(map[string]*DailyStat, len(in.Daily)),
		Providers: make(map[string]*ProviderStat, len(in.Providers)),
		Apps:      make(map[string]*AppStat, len(in.Apps)),
	}
	for k, v := range in.Daily {
		cp := *v
		out.Daily[k] = &cp
	}
	for k, v := range in.Providers {
		cp := *v
		out.Providers[k] = &cp
	}
	for k, v := range in.Apps {
		cp := *v
		out.Apps[k] = &cp
	}
	return out
}

func appendJSONL(path string, rec UtteranceRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func rewriteJSONLAtomic(path string, recs []UtteranceRecord) error {
	var sb strings.Builder
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		sb.Write(b)
		sb.WriteByte('\n')
	}
	return writeFileAtomic(path, []byte(sb.String()))
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return writeFileAtomic(path, b)
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmp, path); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}

func newRecordID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return fmt.Sprintf("%x-%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}
