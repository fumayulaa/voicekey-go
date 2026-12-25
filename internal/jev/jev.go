package jev

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	OfficialEndpoint       = "https://api.typesafe.ai/v1/systemone"
	DefaultModel           = "jev-latest"
	DefaultTimeout         = 8 * time.Second
	SelectionWaitDefaultMS = 2500
	SelectionWaitMinMS     = 500
	SelectionWaitMaxMS     = 5000

	goalText         = "Several speech recognizers transcribed the same spoken utterance. Which transcript is the best rendition of it?"
	instructionsText = "Pick the transcript that is the most accurate, complete and natural rendition of the spoken utterance: no mis-recognised or hallucinated words, no dropped words, sensible punctuation. When in doubt, prefer the transcript that a careful listener would have written down."
	errBodyChars     = 200
)

var Samples = [2]string{"今天下午三点开会", "今天下午三点开灰"}

type Mode string

const (
	ModeOff      Mode = "off"
	ModeOfficial Mode = "official"
	ModeYce      Mode = "yce"
)

type SelectionThreshold string

const (
	ThresholdHalf      SelectionThreshold = "half"
	ThresholdTwoThirds SelectionThreshold = "twoThirds"
	ThresholdAll       SelectionThreshold = "all"
)

// ThresholdCount returns the minimum finalized channels required to trigger early selection.
func ThresholdCount(participating int, mode SelectionThreshold) int {
	if participating <= 0 {
		return 0
	}
	switch mode {
	case ThresholdHalf:
		return (participating + 1) / 2
	case ThresholdAll:
		return participating
	default:
		return participating - participating/3
	}
}

func (t SelectionThreshold) Reached(finals, participating int) bool {
	return participating > 0 && finals >= ThresholdCount(participating, t)
}

type Config struct {
	Mode               Mode               `json:"mode"`
	Key                string             `json:"key"`
	Endpoint           string             `json:"endpoint"`
	Model              string             `json:"model"`
	Pool               string             `json:"pool"`
	SelectionThreshold SelectionThreshold `json:"selectionThreshold"`
	SelectionWaitMS    uint64             `json:"selectionWaitMs"`
}

func DefaultConfig() Config {
	return Config{
		Mode:               ModeOff,
		SelectionThreshold: ThresholdTwoThirds,
		SelectionWaitMS:    SelectionWaitDefaultMS,
	}
}

func (c *Config) UnmarshalJSON(data []byte) error {
	type rawConfig struct {
		Mode               Mode            `json:"mode"`
		Key                string          `json:"key"`
		Endpoint           string          `json:"endpoint"`
		Model              string          `json:"model"`
		Pool               string          `json:"pool"`
		SelectionThreshold string          `json:"selectionThreshold"`
		SelectionWaitMS    json.RawMessage `json:"selectionWaitMs"`
	}
	var raw rawConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw.Mode {
	case ModeOff, ModeOfficial, ModeYce:
		c.Mode = raw.Mode
	default:
		c.Mode = ModeOff
	}
	c.Key = raw.Key
	c.Endpoint = raw.Endpoint
	c.Model = raw.Model
	c.Pool = raw.Pool
	switch SelectionThreshold(raw.SelectionThreshold) {
	case ThresholdHalf:
		c.SelectionThreshold = ThresholdHalf
	case ThresholdAll:
		c.SelectionThreshold = ThresholdAll
	default:
		c.SelectionThreshold = ThresholdTwoThirds
	}
	c.SelectionWaitMS = parseSelectionWait(raw.SelectionWaitMS)
	c.SanitizeSelection()
	return nil
}

func parseSelectionWait(raw json.RawMessage) uint64 {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return SelectionWaitDefaultMS
	}
	var u uint64
	if err := json.Unmarshal(raw, &u); err == nil {
		return clampWait(u)
	}
	var i int64
	if err := json.Unmarshal(raw, &i); err == nil {
		if i < 0 {
			return SelectionWaitMinMS
		}
		return clampWait(uint64(i))
	}
	return SelectionWaitDefaultMS
}

func clampWait(ms uint64) uint64 {
	if ms < SelectionWaitMinMS {
		return SelectionWaitMinMS
	}
	if ms > SelectionWaitMaxMS {
		return SelectionWaitMaxMS
	}
	return ms
}

func (c *Config) SanitizeSelection() {
	if c.SelectionThreshold != ThresholdHalf && c.SelectionThreshold != ThresholdAll {
		c.SelectionThreshold = ThresholdTwoThirds
	}
	if c.SelectionWaitMS == 0 {
		c.SelectionWaitMS = SelectionWaitMinMS
	}
	c.SelectionWaitMS = clampWait(c.SelectionWaitMS)
}

func ConfigFromJSON(s string) Config {
	c := DefaultConfig()
	if strings.TrimSpace(s) == "" {
		return c
	}
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		return DefaultConfig()
	}
	c.SanitizeSelection()
	return c
}

func (c Config) EffectiveModel() string {
	m := strings.TrimSpace(c.Model)
	if c.Mode == ModeOfficial && m != "" {
		return m
	}
	return DefaultModel
}

func (c Config) Targets() ([]Target, error) {
	switch c.Mode {
	case ModeOff, "":
		return nil, errors.New("智能选择未开启")
	case ModeOfficial:
		key := strings.TrimSpace(c.Key)
		if key == "" {
			return nil, errors.New("请填写 API Key")
		}
		return []Target{{
			Alias:    "official",
			Key:      key,
			Endpoint: Endpoint(c.Endpoint),
		}}, nil
	case ModeYce:
		t := ParsePool(c.Pool)
		if len(t) == 0 {
			return nil, errors.New("没有可用的 key 行")
		}
		return t, nil
	default:
		return nil, errors.New("智能选择未开启")
	}
}

type Protocol int

const (
	ProtocolSystemOne Protocol = iota
	ProtocolDecisions
)

type Target struct {
	Alias    string `json:"alias"`
	Key      string `json:"key"`
	Endpoint string `json:"endpoint"`
}

type Picked struct {
	Index int    `json:"index"`
	Alias string `json:"alias"`
	MS    uint64 `json:"ms"`
}

type Tested struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
	Alias string `json:"alias"`
	MS    uint64 `json:"ms"`
	Key   string `json:"key"`
}

type ErrorKind int

const (
	ErrConfig ErrorKind = iota
	ErrKey
	ErrStatus
	ErrNet
	ErrPayload
)

type Error struct {
	Kind   ErrorKind
	Status int
	Body   string
	Msg    string
}

func (e *Error) Error() string {
	switch e.Kind {
	case ErrKey, ErrStatus:
		return fmt.Sprintf("HTTP %d：%s", e.Status, clip(e.Body))
	default:
		return e.Msg
	}
}

func (e *Error) Retryable() bool {
	switch e.Kind {
	case ErrKey, ErrNet, ErrPayload:
		return true
	case ErrStatus:
		return e.Status >= 500
	default:
		return false
	}
}

func clip(s string) string {
	r := []rune(s)
	if len(r) <= errBodyChars {
		return s
	}
	return string(r[:errBodyChars])
}

// DetectProtocol inspects only the URL path (ignoring query string).
func DetectProtocol(endpoint string) Protocol {
	ep := strings.TrimSpace(endpoint)
	var path string
	if u, err := url.Parse(ep); err == nil && u.Scheme != "" {
		path = u.Path
	} else {
		path = strings.SplitN(strings.SplitN(ep, "?", 2)[0], "#", 2)[0]
	}
	if strings.HasSuffix(strings.TrimRight(path, "/"), "/decisions") {
		return ProtocolDecisions
	}
	return ProtocolSystemOne
}

// Endpoint normalizes a user-supplied endpoint URL matching jev.rs::endpoint().
func Endpoint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return OfficialEndpoint
	}
	lower := strings.ToLower(raw)
	full := raw
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		full = "https://" + raw
	}
	u, err := url.Parse(full)
	if err != nil {
		return full
	}
	p := strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(p, "/systemone"), strings.HasSuffix(p, "/decisions"):
		u.Path = p
	case strings.HasSuffix(p, "/v1"):
		u.Path = p + "/systemone"
	default:
		u.Path = p + "/v1/systemone"
	}
	return u.String()
}

// ParsePool parses alias|key|endpoint lines (2 or 3 segments).
func ParsePool(text string) []Target {
	var out []Target
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 || len(parts) > 3 {
			continue
		}
		alias := strings.TrimSpace(parts[0])
		key := strings.TrimSpace(parts[1])
		if alias == "" || key == "" {
			continue
		}
		ep := ""
		if len(parts) == 3 {
			ep = strings.TrimSpace(parts[2])
		}
		out = append(out, Target{
			Alias:    alias,
			Key:      key,
			Endpoint: Endpoint(ep),
		})
	}
	return out
}

// BuildBody constructs the mutually-exclusive SystemOne or Decisions request payload.
func BuildBody(p Protocol, model string, texts []string, requestID string) map[string]any {
	criteria := make(map[string]string, len(texts))
	for i, t := range texts {
		criteria[fmt.Sprintf("cand_%d", i)] = t
	}
	state := map[string]any{"goal": goalText}
	questions := map[string]any{
		"pick": map[string]any{
			"type":         "choice",
			"instructions": instructionsText,
			"criteria":     criteria,
		},
	}
	if p == ProtocolDecisions {
		return map[string]any{
			"request_id": requestID,
			"state":      state,
			"questions":  questions,
		}
	}
	return map[string]any{
		"model":     model,
		"state":     state,
		"questions": questions,
	}
}

// Best returns the index in [0, n) with the highest probability in answers.pick.probabilities.
// Ties break in favor of the lower index.
func Best(resp map[string]any, n int) (int, bool) {
	answers, ok := resp["answers"].(map[string]any)
	if !ok {
		return 0, false
	}
	pick, ok := answers["pick"].(map[string]any)
	if !ok {
		return 0, false
	}
	probs, ok := pick["probabilities"].(map[string]any)
	if !ok {
		return 0, false
	}
	found := false
	bestIdx := 0
	var bestVal float64
	for i := 0; i < n; i++ {
		v, ok := probs[fmt.Sprintf("cand_%d", i)].(float64)
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if !found || v > bestVal {
			found = true
			bestIdx = i
			bestVal = v
		}
	}
	return bestIdx, found
}

// Mask returns first7 + "…" + last4, or "****" when length <= 12 runes.
func Mask(key string) string {
	r := []rune(key)
	if len(r) <= 12 {
		return "****"
	}
	return string(r[:7]) + "…" + string(r[len(r)-4:])
}

func randomUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func attempt(ctx context.Context, client *http.Client, t Target, model string, texts []string, remaining time.Duration) (int, *Error) {
	reqCtx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	payload, err := json.Marshal(BuildBody(DetectProtocol(t.Endpoint), model, texts, randomUUID()))
	if err != nil {
		return 0, &Error{Kind: ErrPayload, Msg: err.Error()}
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, t.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, &Error{Kind: ErrNet, Msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.Key)
	resp, err := client.Do(req)
	if err != nil {
		return 0, &Error{Kind: ErrNet, Msg: err.Error()}
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, &Error{Kind: ErrNet, Msg: err.Error()}
	}
	text := string(bodyBytes)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var v map[string]any
		if err := json.Unmarshal(bodyBytes, &v); err != nil {
			return 0, &Error{Kind: ErrPayload, Msg: "响应不是 JSON：" + clip(text)}
		}
		idx, ok := Best(v, len(texts))
		if !ok {
			return 0, &Error{Kind: ErrPayload, Msg: "响应缺少 answers.pick.probabilities：" + clip(text)}
		}
		return idx, nil
	}
	switch resp.StatusCode {
	case 401, 402, 403, 429:
		return 0, &Error{Kind: ErrKey, Status: resp.StatusCode, Body: text}
	default:
		if resp.StatusCode >= 400 && resp.StatusCode <= 599 {
			return 0, &Error{Kind: ErrStatus, Status: resp.StatusCode, Body: text}
		}
		return 0, &Error{Kind: ErrPayload, Msg: fmt.Sprintf("HTTP %d：%s", resp.StatusCode, clip(text))}
	}
}

func run(ctx context.Context, client *http.Client, targets []Target, model string, texts []string, deadline time.Duration) (Picked, int, error) {
	if len(targets) == 0 {
		return Picked{}, 0, &Error{Kind: ErrConfig, Msg: "没有可用的 key 行"}
	}
	if len(texts) < 2 {
		return Picked{}, 0, &Error{Kind: ErrConfig, Msg: "至少需要两条候选转写"}
	}
	if client == nil {
		client = &http.Client{}
	}
	start := time.Now()
	last := &Error{Kind: ErrNet, Msg: "等待 Jev 超时"}
	for i, t := range targets {
		remaining := deadline - time.Since(start)
		if remaining <= 0 {
			break
		}
		idx, jerr := attempt(ctx, client, t, model, texts, remaining)
		if jerr == nil {
			return Picked{
				Index: idx,
				Alias: t.Alias,
				MS:    uint64(time.Since(start).Milliseconds()),
			}, i, nil
		}
		last = jerr
		if !jerr.Retryable() {
			break
		}
	}
	return Picked{}, 0, last
}

// PickWith runs selection over explicit targets with a total timeout deadline.
func PickWith(ctx context.Context, targets []Target, model string, texts []string, deadline time.Duration) (Picked, error) {
	p, _, err := run(ctx, nil, targets, model, texts, deadline)
	return p, err
}

// Pick runs selection using cfg and DefaultTimeout (8s).
func Pick(ctx context.Context, cfg Config, texts []string) (Picked, error) {
	targets, err := cfg.Targets()
	if err != nil {
		return Picked{}, &Error{Kind: ErrConfig, Msg: err.Error()}
	}
	return PickWith(ctx, targets, cfg.EffectiveModel(), texts, DefaultTimeout)
}

// Test sends Samples through cfg and returns the chosen text with a masked key.
func Test(ctx context.Context, cfg Config) (Tested, error) {
	targets, err := cfg.Targets()
	if err != nil {
		return Tested{}, &Error{Kind: ErrConfig, Msg: err.Error()}
	}
	texts := []string{Samples[0], Samples[1]}
	p, ti, err := run(ctx, nil, targets, cfg.EffectiveModel(), texts, DefaultTimeout)
	if err != nil {
		return Tested{}, err
	}
	return Tested{
		Index: p.Index,
		Text:  texts[p.Index],
		Alias: p.Alias,
		MS:    p.MS,
		Key:   Mask(targets[ti].Key),
	}, nil
}
