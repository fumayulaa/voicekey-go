package vkplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// HotwordRule defines one literal or regular-expression replacement rule.
type HotwordRule struct {
	From            string `json:"from"`
	To              string `json:"to"`
	CaseInsensitive bool   `json:"caseInsensitive,omitempty"`
	Regex           bool   `json:"regex,omitempty"`
}

// HotwordTextPlugin applies deterministic hotword / homophone corrections
// (e.g., domain terms such as "分析牌" -> "安卓版", "magpy" -> "Magpie").
type HotwordTextPlugin struct {
	Name  string
	rules []compiledHotwordRule
}

type compiledHotwordRule struct {
	re *regexp.Regexp
	to string
}

// NewHotwordTextPlugin compiles hotword rules ordered longest-first to avoid
// shorter rules shadowing longer multi-word terms.
func NewHotwordTextPlugin(name string, rules []HotwordRule) (*HotwordTextPlugin, error) {
	sorted := make([]HotwordRule, 0, len(rules))
	for _, r := range rules {
		if strings.TrimSpace(r.From) == "" {
			continue
		}
		sorted = append(sorted, r)
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return len(sorted[i].From) > len(sorted[j].From)
	})
	compiled := make([]compiledHotwordRule, 0, len(sorted))
	for _, r := range sorted {
		pat := r.From
		if !r.Regex {
			pat = regexp.QuoteMeta(pat)
		}
		if r.CaseInsensitive {
			pat = "(?i)" + pat
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("vkplugin: invalid hotword rule %q: %w", r.From, err)
		}
		compiled = append(compiled, compiledHotwordRule{re: re, to: r.To})
	}
	if name == "" {
		name = "text.hotwords"
	}
	return &HotwordTextPlugin{Name: name, rules: compiled}, nil
}

func (p *HotwordTextPlugin) ID() string { return p.Name }

func (p *HotwordTextPlugin) Process(_ context.Context, text string, _ TextMeta) (string, error) {
	out := text
	for _, r := range p.rules {
		out = r.re.ReplaceAllString(out, r.to)
	}
	return out, nil
}

// PunctuationTextPlugin normalizes trailing punctuation, spacing, and optional
// CJK-ASCII spacing.
type PunctuationTextPlugin struct {
	StripTrailing    bool
	AddTrailingSpace bool
	SpaceCJKASCII    bool
}

func (p *PunctuationTextPlugin) ID() string { return "text.punctuation" }

func (p *PunctuationTextPlugin) Process(_ context.Context, text string, _ TextMeta) (string, error) {
	out := strings.TrimSpace(text)
	if out == "" {
		return "", nil
	}
	if p.SpaceCJKASCII {
		out = insertCJKASCIISpace(out)
	}
	if p.StripTrailing {
		out = strings.TrimRightFunc(out, func(r rune) bool {
			switch r {
			case '.', ',', '!', '?', ';', ':', '。', '，', '！', '？', '；', '：', '、':
				return true
			default:
				return false
			}
		})
	}
	if p.AddTrailingSpace && out != "" {
		out += " "
	}
	return out, nil
}

func insertCJKASCIISpace(s string) string {
	rs := []rune(s)
	if len(rs) < 2 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i, r := range rs {
		b.WriteRune(r)
		if i+1 >= len(rs) {
			break
		}
		next := rs[i+1]
		if (isCJKRune(r) && isASCIIAlnum(next)) || (isASCIIAlnum(r) && isCJKRune(next)) {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r)
}

func isASCIIAlnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// OpenAIPolishConfig configures an OpenAI-compatible fast LLM text polisher.
type OpenAIPolishConfig struct {
	Name          string        `json:"name,omitempty"`
	BaseURL       string        `json:"baseUrl"`
	APIKey        string        `json:"apiKey,omitempty"`
	Model         string        `json:"model"`
	SystemPrompt  string        `json:"systemPrompt,omitempty"`
	TimeoutMS     int           `json:"timeoutMs,omitempty"`
	FallbackToRaw bool          `json:"fallbackToRaw,omitempty"`
	HTTPClient    *http.Client  `json:"-"`
}

const defaultPolishPrompt = "你是语音输入后处理助手。请仅做最小限度的口语去噪（如去掉无意义的“嗯/呃”和明显自我改口前的废话）、修正同音错字并补齐自然标点，严禁改变说话人原意或增加额外解释，只输出润色后的纯文本。"

// OpenAIPolishTextPlugin calls an OpenAI-compatible /chat/completions endpoint
// with strict timeout enforcement and safe fallback to raw ASR output.
type OpenAIPolishTextPlugin struct {
	cfg OpenAIPolishConfig
}

func NewOpenAIPolishTextPlugin(cfg OpenAIPolishConfig) *OpenAIPolishTextPlugin {
	if cfg.TimeoutMS <= 0 {
		cfg.TimeoutMS = 2500
	}
	if strings.TrimSpace(cfg.SystemPrompt) == "" {
		cfg.SystemPrompt = defaultPolishPrompt
	}
	if strings.TrimSpace(cfg.Name) == "" {
		cfg.Name = "text.openai_polish"
	}
	return &OpenAIPolishTextPlugin{cfg: cfg}
}

func (p *OpenAIPolishTextPlugin) ID() string { return p.cfg.Name }

func (p *OpenAIPolishTextPlugin) Process(ctx context.Context, text string, _ TextMeta) (string, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.TrimSpace(p.cfg.BaseURL) == "" || strings.TrimSpace(p.cfg.Model) == "" {
		return text, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(p.cfg.TimeoutMS)*time.Millisecond)
	defer cancel()

	endpoint := strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}

	payload := map[string]any{
		"model":       p.cfg.Model,
		"temperature": 0.1,
		"messages": []map[string]string{
			{"role": "system", "content": p.cfg.SystemPrompt},
			{"role": "user", "content": trimmed},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		if p.cfg.FallbackToRaw {
			return text, nil
		}
		return text, err
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		if p.cfg.FallbackToRaw {
			return text, nil
		}
		return text, err
	}
	req.Header.Set("Content-Type", "application/json")
	if k := strings.TrimSpace(p.cfg.APIKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}

	client := p.cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: time.Duration(p.cfg.TimeoutMS)*time.Millisecond + 500*time.Millisecond}
	}
	resp, err := client.Do(req)
	if err != nil {
		if p.cfg.FallbackToRaw {
			return text, nil
		}
		return text, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		if p.cfg.FallbackToRaw {
			return text, nil
		}
		return text, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err = fmt.Errorf("vkplugin: polish HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		if p.cfg.FallbackToRaw {
			return text, nil
		}
		return text, err
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		if p.cfg.FallbackToRaw {
			return text, nil
		}
		return text, err
	}
	if len(parsed.Choices) == 0 {
		return text, nil
	}
	out := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if out == "" {
		return text, nil
	}
	return out, nil
}

// ChainTextPlugin composes multiple TextPlugins sequentially into one TextPlugin (插件套插件).
type ChainTextPlugin struct {
	Name    string
	Plugins []TextPlugin
}

func (c *ChainTextPlugin) ID() string {
	if c.Name != "" {
		return c.Name
	}
	return "text.chain"
}

func (c *ChainTextPlugin) Process(ctx context.Context, text string, meta TextMeta) (string, error) {
	cur := text
	for _, p := range c.Plugins {
		if p == nil {
			continue
		}
		next, err := p.Process(ctx, cur, meta)
		if err != nil {
			return cur, err
		}
		cur = next
	}
	return cur, nil
}
