package vkprofile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/internal/providers"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
)

// OpenAIProviderPrefix namespaces Bundle.OpenAIEndpoints inside the provider registry.
const OpenAIProviderPrefix = "openai:"

// ProfileSummary is a lightweight descriptor suitable for mobile/desktop pickers.
type ProfileSummary struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Active      bool     `json:"active"`
}

// EngineOptions configures a multi-profile VoiceKey Engine.
type EngineOptions struct {
	DataDir        string
	Bundle         *Bundle
	ExtraProviders []vkplugin.Provider
	SkipBuiltins   bool
}

// Engine is VoiceKey's embeddable, multi-profile speech runtime.
// It manages leaf providers (built-in 9 cloud ASR engines, OpenAI-compatible HTTP
// endpoints, and caller-registered custom/WASM providers), compiles declarative
// Profile trees into nested vkplugin.Provider pipelines, and itself can be embedded
// as a single vkplugin.Provider via AsProvider().
type Engine struct {
	mu       sync.RWMutex
	dataDir  string
	bundle   Bundle
	baseReg  map[string]vkplugin.Provider
	compiled map[string]vkplugin.Provider
}

// NewEngine constructs a ready-to-use multi-profile Engine.
func NewEngine(opts EngineOptions) (*Engine, error) {
	dir := strings.TrimSpace(opts.DataDir)
	if dir != "" {
		_ = os.MkdirAll(dir, 0o700)
	}
	e := &Engine{
		dataDir:  dir,
		baseReg:  make(map[string]vkplugin.Provider),
		compiled: make(map[string]vkplugin.Provider),
	}
	if !opts.SkipBuiltins {
		for _, p := range providers.AllBuiltinProviders(dir) {
			if p != nil {
				e.baseReg[p.Manifest().ID] = p
			}
		}
	}
	for _, p := range opts.ExtraProviders {
		if p != nil {
			e.baseReg[p.Manifest().ID] = p
		}
	}

	b := DefaultBundle()
	if opts.Bundle != nil {
		b = *opts.Bundle
	} else if dir != "" {
		if loaded, err := LoadBundleFile(filepath.Join(dir, "profiles.json")); err == nil {
			b = loaded
		}
	}
	if err := e.ApplyBundle(b); err != nil {
		return nil, err
	}
	return e, nil
}

// LoadBundleFile loads and validates a profiles.json file.
func LoadBundleFile(path string) (Bundle, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Bundle{}, err
	}
	return ParseBundleJSON(raw)
}

// SaveBundleFile persists a validated Bundle atomically with 0600 permissions.
func SaveBundleFile(path string, b Bundle) error {
	b.Normalize()
	if err := b.Validate(); err != nil {
		return err
	}
	return settings.WriteJSONAtomic(path, b, 0o600)
}

// RegisterProvider adds or overrides a leaf provider plugin (e.g., WASM or offline engine)
// and recompiles all profiles.
func (e *Engine) RegisterProvider(p vkplugin.Provider) error {
	if p == nil {
		return errors.New("vkprofile: cannot register nil provider")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.baseReg[p.Manifest().ID] = p
	return e.recompileLocked(e.bundle)
}

// RegisteredProviderIDs returns sorted IDs of all available leaf providers.
func (e *Engine) RegisteredProviderIDs() []string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	ids := make([]string, 0, len(e.baseReg)+len(e.bundle.OpenAIEndpoints))
	for id := range e.baseReg {
		ids = append(ids, id)
	}
	for name := range e.bundle.OpenAIEndpoints {
		ids = append(ids, OpenAIProviderPrefix+name)
	}
	sort.Strings(ids)
	return ids
}

// ApplyBundleJSON validates and atomically swaps the active multi-profile Bundle.
func (e *Engine) ApplyBundleJSON(raw []byte) error {
	b, err := ParseBundleJSON(raw)
	if err != nil {
		return err
	}
	return e.ApplyBundle(b)
}

// ApplyBundle validates, compiles all profile trees, and atomically swaps them in.
func (e *Engine) ApplyBundle(b Bundle) error {
	b.Normalize()
	if err := b.Validate(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.recompileLocked(b)
}

func (e *Engine) recompileLocked(b Bundle) error {
	// Build effective leaf registry = baseReg + Bundle.OpenAIEndpoints.
	eff := make(map[string]vkplugin.Provider, len(e.baseReg)+len(b.OpenAIEndpoints))
	for k, v := range e.baseReg {
		eff[k] = v
	}
	for name, cfg := range b.OpenAIEndpoints {
		if cfg.ID == "" {
			cfg.ID = OpenAIProviderPrefix + name
		}
		if cfg.Name == "" {
			cfg.Name = name
		}
		eff[OpenAIProviderPrefix+name] = vkplugin.NewOpenAIHTTPProvider(cfg)
	}

	byID := make(map[string]*Profile, len(b.Profiles))
	for i := range b.Profiles {
		byID[b.Profiles[i].ID] = &b.Profiles[i]
	}

	compiled := make(map[string]vkplugin.Provider, len(b.Profiles))
	for i := range b.Profiles {
		p := &b.Profiles[i]
		prov, err := compileProfile(p, &b, byID, eff, map[string]bool{p.ID: true})
		if err != nil {
			return fmt.Errorf("vkprofile: compile profile %q: %w", p.ID, err)
		}
		compiled[p.ID] = prov
	}

	e.bundle = b
	e.compiled = compiled
	return nil
}

func compileProfile(p *Profile, b *Bundle, byID map[string]*Profile, eff map[string]vkplugin.Provider, visited map[string]bool) (vkplugin.Provider, error) {
	child, err := compileNode(&p.ASR, b, byID, eff, visited)
	if err != nil {
		return nil, err
	}
	audioPlugins := buildAudioPlugins(p.Audio)
	textPlugins, err := buildTextPlugins(p.Text, b.SharedHotwords)
	if err != nil {
		return nil, err
	}
	return vkplugin.NewPipelineProvider(vkplugin.PipelineConfig{
		ID:                 "profile:" + p.ID,
		Name:               p.Name,
		Child:              child,
		AudioPlugins:       audioPlugins,
		TextPlugins:        textPlugins,
		ApplyTextToPartial: p.Text.ApplyToPartial,
	})
}

func compileNode(n *NodeSpec, b *Bundle, byID map[string]*Profile, eff map[string]vkplugin.Provider, visited map[string]bool) (vkplugin.Provider, error) {
	switch strings.ToLower(strings.TrimSpace(n.Type)) {
	case "provider":
		id := strings.TrimSpace(n.ProviderID)
		p, ok := eff[id]
		if !ok {
			return nil, fmt.Errorf("unknown provider %q", id)
		}
		return p, nil

	case "parallel":
		children := make([]vkplugin.Provider, 0, len(n.Children))
		for i := range n.Children {
			c, err := compileNode(&n.Children[i], b, byID, eff, visited)
			if err != nil {
				return nil, err
			}
			children = append(children, c)
		}
		return vkplugin.NewParallelProvider(vkplugin.ParallelConfig{
			ID:           n.ID,
			Children:     children,
			Selector:     buildSelector(n.Selector, b),
			PartialMode:  n.PartialMode,
			GraceTimeout: time.Duration(n.GraceTimeoutMS) * time.Millisecond,
			FinalTimeout: time.Duration(n.FinalTimeoutMS) * time.Millisecond,
		})

	case "failover":
		children := make([]vkplugin.Provider, 0, len(n.Children))
		for i := range n.Children {
			c, err := compileNode(&n.Children[i], b, byID, eff, visited)
			if err != nil {
				return nil, err
			}
			children = append(children, c)
		}
		return vkplugin.NewFailoverProvider(vkplugin.FailoverConfig{
			ID:       n.ID,
			Children: children,
			Strategy: n.Strategy,
			Cooldown: time.Duration(n.CooldownMS) * time.Millisecond,
		})

	case "pipeline":
		child, err := compileNode(n.Child, b, byID, eff, visited)
		if err != nil {
			return nil, err
		}
		var audioPlugins []vkplugin.AudioPlugin
		if n.Audio != nil {
			audioPlugins = buildAudioPlugins(*n.Audio)
		}
		var textPlugins []vkplugin.TextPlugin
		var applyPartial bool
		if n.Text != nil {
			textPlugins, err = buildTextPlugins(*n.Text, b.SharedHotwords)
			if err != nil {
				return nil, err
			}
			applyPartial = n.Text.ApplyToPartial
		}
		return vkplugin.NewPipelineProvider(vkplugin.PipelineConfig{
			ID:                 n.ID,
			Child:              child,
			AudioPlugins:       audioPlugins,
			TextPlugins:        textPlugins,
			ApplyTextToPartial: applyPartial,
		})

	case "profile_ref":
		ref := strings.TrimSpace(n.ProfileRef)
		if visited[ref] {
			return nil, fmt.Errorf("cyclic profile_ref %q", ref)
		}
		target, ok := byID[ref]
		if !ok {
			return nil, fmt.Errorf("profile_ref %q not found", ref)
		}
		nextVisited := make(map[string]bool, len(visited)+1)
		for k, v := range visited {
			nextVisited[k] = v
		}
		nextVisited[ref] = true
		return compileProfile(target, b, byID, eff, nextVisited)

	default:
		return nil, fmt.Errorf("unsupported node type %q", n.Type)
	}
}

func buildAudioPlugins(spec AudioChainSpec) []vkplugin.AudioPlugin {
	var out []vkplugin.AudioPlugin
	if spec.LeadSilenceMS > 0 {
		out = append(out, &vkplugin.LeadSilenceAudioPlugin{Millis: spec.LeadSilenceMS})
	}
	if spec.GainDB != 0 {
		out = append(out, &vkplugin.GainAudioPlugin{GainDB: spec.GainDB})
	}
	if m := strings.TrimSpace(spec.VoicePrivacyMode); m != "" {
		norm := dsp.NormalizeVoicePrivacyMode(m)
		if norm != dsp.VoicePrivacyOff {
			out = append(out, &vkplugin.VoicePrivacyAudioPlugin{Mode: norm})
		}
	}
	return out
}

func buildTextPlugins(spec TextChainSpec, sharedHotwords []vkplugin.HotwordRule) ([]vkplugin.TextPlugin, error) {
	var out []vkplugin.TextPlugin
	var rules []vkplugin.HotwordRule
	if spec.UseSharedHotwords && len(sharedHotwords) > 0 {
		rules = append(rules, sharedHotwords...)
	}
	if len(spec.Hotwords) > 0 {
		rules = append(rules, spec.Hotwords...)
	}
	if len(rules) > 0 {
		hw, err := vkplugin.NewHotwordTextPlugin("text.hotwords", rules)
		if err != nil {
			return nil, err
		}
		out = append(out, hw)
	}
	if spec.StripTrailingPunct || spec.AddTrailingSpace || spec.SpaceCJKASCII {
		out = append(out, &vkplugin.PunctuationTextPlugin{
			StripTrailing:    spec.StripTrailingPunct,
			AddTrailingSpace: spec.AddTrailingSpace,
			SpaceCJKASCII:    spec.SpaceCJKASCII,
		})
	}
	if spec.Polish != nil && strings.TrimSpace(spec.Polish.BaseURL) != "" && strings.TrimSpace(spec.Polish.Model) != "" {
		cfg := *spec.Polish
		cfg.FallbackToRaw = true
		out = append(out, vkplugin.NewOpenAIPolishTextPlugin(cfg))
	}
	return out, nil
}

func buildSelector(sel string, b *Bundle) vkplugin.CandidateSelector {
	switch strings.ToLower(strings.TrimSpace(sel)) {
	case "fastest":
		return vkplugin.FastestSelector{}
	case "longest":
		return vkplugin.LongestSelector{}
	case "jev":
		return vkplugin.JevSelector{Config: b.Jev}
	default:
		return vkplugin.PrimarySelector{}
	}
}

// Bundle returns a copy of the currently active Bundle.
func (e *Engine) Bundle() Bundle {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.bundle
}

// BundleJSON serializes the current Bundle to pretty JSON.
func (e *Engine) BundleJSON() ([]byte, error) {
	e.mu.RLock()
	b := e.bundle
	e.mu.RUnlock()
	return json.MarshalIndent(b, "", "  ")
}

// ActiveProfileID returns the ID of the currently selected profile.
func (e *Engine) ActiveProfileID() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.bundle.ActiveProfile
}

// SetActiveProfile switches the default profile at runtime.
func (e *Engine) SetActiveProfile(profileID string) error {
	profileID = strings.TrimSpace(profileID)
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.compiled[profileID]; !ok {
		return fmt.Errorf("vkprofile: profile %q not found", profileID)
	}
	e.bundle.ActiveProfile = profileID
	return nil
}

// ListProfiles returns ordered ProfileSummary entries for UI/CLI display.
func (e *Engine) ListProfiles() []ProfileSummary {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]ProfileSummary, 0, len(e.bundle.Profiles))
	for _, p := range e.bundle.Profiles {
		out = append(out, ProfileSummary{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
			Tags:        append([]string(nil), p.Tags...),
			Active:      p.ID == e.bundle.ActiveProfile,
		})
	}
	return out
}

// ResolveProvider returns the compiled vkplugin.Provider for profileID
// (or the active profile if profileID is empty).
func (e *Engine) ResolveProvider(profileID string) (vkplugin.Provider, string, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	id := strings.TrimSpace(profileID)
	if id == "" {
		id = e.bundle.ActiveProfile
	}
	p, ok := e.compiled[id]
	if !ok {
		return nil, "", fmt.Errorf("vkprofile: profile %q not found", id)
	}
	return p, id, nil
}

// AsProvider returns a dynamic Provider adapter that embeds this entire Engine
// (and its hot-swappable active/named profile) as a single standard vkplugin.Provider!
func (e *Engine) AsProvider(profileID string) vkplugin.Provider {
	return &engineProviderAdapter{engine: e, profileID: strings.TrimSpace(profileID)}
}

// Prewarm pre-warms connections for the specified (or active) profile.
func (e *Engine) Prewarm(ctx context.Context, profileID string) error {
	p, _, err := e.ResolveProvider(profileID)
	if err != nil {
		return err
	}
	return p.Prewarm(ctx)
}

// StartSession starts a speech recognition session using the specified (or active) profile.
func (e *Engine) StartSession(ctx context.Context, profileID, sessionID string, onEvent func(vkplugin.TranscriptEvent)) (vkplugin.Session, error) {
	p, resolvedID, err := e.ResolveProvider(profileID)
	if err != nil {
		return nil, err
	}
	ctx = vkplugin.WithProfileID(ctx, resolvedID)
	return p.StartSession(ctx, sessionID, onEvent)
}

// Close closes all registered leaf providers.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var firstErr error
	for _, p := range e.baseReg {
		if err := p.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type engineProviderAdapter struct {
	engine    *Engine
	profileID string
}

func (a *engineProviderAdapter) Manifest() vkplugin.PluginManifest {
	if p, id, err := a.engine.ResolveProvider(a.profileID); err == nil {
		m := p.Manifest()
		m.ID = "voicekey:" + id
		return m
	}
	return vkplugin.PluginManifest{
		ID:      "voicekey:engine",
		Name:    "VoiceKey Profile Engine",
		Version: "1.0.0",
		API:     "v1",
		Kind:    "composite",
		Builtin: true,
		Enabled: true,
		Audio:   vkplugin.DefaultSpeechSpec(),
	}
}

func (a *engineProviderAdapter) Init(cfg map[string]any, _ string) error {
	if raw, ok := cfg["profilesJson"].(string); ok && strings.TrimSpace(raw) != "" {
		if err := a.engine.ApplyBundleJSON([]byte(raw)); err != nil {
			return err
		}
	}
	if pid, ok := cfg["activeProfile"].(string); ok && strings.TrimSpace(pid) != "" {
		return a.engine.SetActiveProfile(pid)
	}
	return nil
}

func (a *engineProviderAdapter) Prewarm(ctx context.Context) error {
	return a.engine.Prewarm(ctx, a.profileID)
}

func (a *engineProviderAdapter) VerifyAuth(ctx context.Context, auth string) error {
	p, _, err := a.engine.ResolveProvider(a.profileID)
	if err != nil {
		return err
	}
	return p.VerifyAuth(ctx, auth)
}

func (a *engineProviderAdapter) StartSession(ctx context.Context, sessionID string, onEvent func(vkplugin.TranscriptEvent)) (vkplugin.Session, error) {
	return a.engine.StartSession(ctx, a.profileID, sessionID, onEvent)
}

func (a *engineProviderAdapter) Close() error {
	return a.engine.Close()
}
