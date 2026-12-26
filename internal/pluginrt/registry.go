package pluginrt

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// Strategy defines how a failover routing group selects its next provider.
type Strategy string

const (
	StrategyOrder  Strategy = "order"
	StrategyRotate Strategy = "rotate"
	StrategySmart  Strategy = "smart"
	StrategyWeight Strategy = "weight"
)

const (
	GroupPrefix       = "group/"
	defaultBaseCool   = 500 * time.Millisecond
	defaultMaxCool    = 30 * time.Second
	defaultEWMAAlpha  = 0.3
)

// GroupMember configures a member provider inside a failover group.
type GroupMember struct {
	ProviderID string `json:"provider_id"`
	Weight     int    `json:"weight,omitempty"`
}

// GroupSpec configures a failover routing group (accessible as "group/<ID>").
type GroupSpec struct {
	ID           string        `json:"id"`
	Name         string        `json:"name,omitempty"`
	Strategy     Strategy      `json:"strategy"`
	Members      []GroupMember `json:"members"`
	BaseCooldown time.Duration `json:"-"`
	MaxCooldown  time.Duration `json:"-"`
}

// ProviderHealth tracks EWMA latency, success rate, and retryable cooldown state.
type ProviderHealth struct {
	Successes    int64     `json:"successes"`
	Failures     int64     `json:"failures"`
	ConsecFails  int       `json:"consec_fails"`
	EWMALatency  float64   `json:"ewma_latency_ms"`
	CooldownUtil time.Time `json:"cooldown_until,omitempty"`
}

func (h *ProviderHealth) successRate() float64 {
	total := h.Successes + h.Failures
	if total == 0 {
		return 1.0
	}
	return float64(h.Successes) / float64(total)
}

func (h *ProviderHealth) inCooldown(now time.Time) bool {
	return !h.CooldownUtil.IsZero() && now.Before(h.CooldownUtil)
}

// ProviderRegistry unifies built-in and external WASM providers plus failover groups.
type ProviderRegistry struct {
	mu        sync.RWMutex
	providers map[string]vktypes.Provider
	groups    map[string]*groupState
	health    map[string]*ProviderHealth
	nowFn     func() time.Time
}

type groupState struct {
	spec    GroupSpec
	rrIndex atomic.Uint64
	wtIndex atomic.Uint64
}

// NewRegistry creates an empty ProviderRegistry.
func NewRegistry() *ProviderRegistry {
	return &ProviderRegistry{
		providers: make(map[string]vktypes.Provider),
		groups:    make(map[string]*groupState),
		health:    make(map[string]*ProviderHealth),
		nowFn:     time.Now,
	}
}

// Register registers a built-in or external WASM Provider by its manifest ID.
func (r *ProviderRegistry) Register(p vktypes.Provider) error {
	if p == nil {
		return errors.New("pluginrt: nil provider")
	}
	id := strings.TrimSpace(p.Manifest().ID)
	if id == "" {
		return errors.New("pluginrt: provider manifest ID is empty")
	}
	if strings.HasPrefix(id, GroupPrefix) {
		return fmt.Errorf("pluginrt: provider ID %q cannot start with %q", id, GroupPrefix)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.providers[id] = p
	if _, ok := r.health[id]; !ok {
		r.health[id] = &ProviderHealth{}
	}
	return nil
}

// Unregister removes a provider by ID and closes it if present.
func (r *ProviderRegistry) Unregister(id string) error {
	r.mu.Lock()
	p, ok := r.providers[id]
	if ok {
		delete(r.providers, id)
	}
	r.mu.Unlock()
	if ok && p != nil {
		return p.Close()
	}
	return nil
}

// DefineGroup registers or updates a failover routing group reachable at "group/<spec.ID>".
func (r *ProviderRegistry) DefineGroup(spec GroupSpec) error {
	id := strings.TrimPrefix(strings.TrimSpace(spec.ID), GroupPrefix)
	if id == "" {
		return errors.New("pluginrt: group ID is empty")
	}
	if len(spec.Members) == 0 {
		return errors.New("pluginrt: group requires at least one member")
	}
	if spec.Strategy == "" {
		spec.Strategy = StrategyOrder
	}
	if spec.BaseCooldown <= 0 {
		spec.BaseCooldown = defaultBaseCool
	}
	if spec.MaxCooldown <= 0 {
		spec.MaxCooldown = defaultMaxCool
	}
	spec.ID = id

	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups[id] = &groupState{spec: spec}
	return nil
}

// Get returns a provider by ID, or a GroupProvider for "group/<id>".
func (r *ProviderRegistry) Get(id string) (vktypes.Provider, bool) {
	if strings.HasPrefix(id, GroupPrefix) {
		gid := strings.TrimPrefix(id, GroupPrefix)
		r.mu.RLock()
		gs, ok := r.groups[gid]
		r.mu.RUnlock()
		if !ok {
			return nil, false
		}
		return &GroupProvider{reg: r, gs: gs}, true
	}
	r.mu.RLock()
	p, ok := r.providers[id]
	r.mu.RUnlock()
	return p, ok
}

// List returns all registered provider IDs and group IDs sorted alphabetically.
func (r *ProviderRegistry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.providers)+len(r.groups))
	for id := range r.providers {
		out = append(out, id)
	}
	for gid := range r.groups {
		out = append(out, GroupPrefix+gid)
	}
	sort.Strings(out)
	return out
}

// Health returns a snapshot of a provider's health metrics.
func (r *ProviderRegistry) Health(providerID string) ProviderHealth {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if h, ok := r.health[providerID]; ok {
		return *h
	}
	return ProviderHealth{}
}

// RecordSuccess updates EWMA latency and clears retryable cooldown for providerID.
func (r *ProviderRegistry) RecordSuccess(providerID string, latencyMS int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.ensureHealthLocked(providerID)
	h.Successes++
	h.ConsecFails = 0
	h.CooldownUtil = time.Time{}
	if latencyMS >= 0 {
		if h.EWMALatency == 0 {
			h.EWMALatency = float64(latencyMS)
		} else {
			h.EWMALatency = defaultEWMAAlpha*float64(latencyMS) + (1-defaultEWMAAlpha)*h.EWMALatency
		}
	}
}

// RecordFailure records a failure and applies exponential backoff cooldown if retryable.
func (r *ProviderRegistry) RecordFailure(providerID string, retryable bool, baseCool, maxCool time.Duration) {
	if baseCool <= 0 {
		baseCool = defaultBaseCool
	}
	if maxCool <= 0 {
		maxCool = defaultMaxCool
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.ensureHealthLocked(providerID)
	h.Failures++
	h.ConsecFails++
	if retryable {
		shift := h.ConsecFails - 1
		if shift > 10 {
			shift = 10
		}
		cool := time.Duration(float64(baseCool) * math.Pow(2, float64(shift)))
		if cool > maxCool {
			cool = maxCool
		}
		h.CooldownUtil = r.nowFn().Add(cool)
	}
}

func (r *ProviderRegistry) ensureHealthLocked(id string) *ProviderHealth {
	h, ok := r.health[id]
	if !ok {
		h = &ProviderHealth{}
		r.health[id] = h
	}
	return h
}

// Close shuts down all registered providers.
func (r *ProviderRegistry) Close() error {
	r.mu.Lock()
	list := make([]vktypes.Provider, 0, len(r.providers))
	for _, p := range r.providers {
		list = append(list, p)
	}
	r.providers = make(map[string]vktypes.Provider)
	r.mu.Unlock()
	var firstErr error
	for _, p := range list {
		if err := p.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// GroupProvider implements vktypes.Provider with strategy-based failover across group members.
type GroupProvider struct {
	reg *ProviderRegistry
	gs  *groupState
}

func (g *GroupProvider) Manifest() vktypes.PluginManifest {
	name := g.gs.spec.Name
	if name == "" {
		name = g.gs.spec.ID
	}
	return vktypes.PluginManifest{
		ID:      GroupPrefix + g.gs.spec.ID,
		Name:    name,
		Version: "1.0.0",
		API:     "v1",
		Kind:    "group",
		Builtin: true,
	}
}

func (g *GroupProvider) Init(_ map[string]any, _ string) error { return nil }

func (g *GroupProvider) Prewarm(ctx context.Context) error {
	order := g.orderedCandidates()
	for _, id := range order {
		if p, ok := g.reg.Get(id); ok {
			if err := p.Prewarm(ctx); err == nil {
				return nil
			}
		}
	}
	return nil
}

func (g *GroupProvider) VerifyAuth(ctx context.Context, auth string) error {
	order := g.orderedCandidates()
	var lastErr error
	for _, id := range order {
		if p, ok := g.reg.Get(id); ok {
			if err := p.VerifyAuth(ctx, auth); err == nil {
				return nil
			} else {
				lastErr = err
			}
		}
	}
	return lastErr
}

func (g *GroupProvider) Close() error { return nil }

func (g *GroupProvider) orderedCandidates() []string {
	now := g.reg.nowFn()
	members := g.gs.spec.Members
	g.reg.mu.RLock()
	active := make([]GroupMember, 0, len(members))
	cooled := make([]GroupMember, 0)
	for _, m := range members {
		if _, ok := g.reg.providers[m.ProviderID]; !ok {
			continue
		}
		h := g.reg.health[m.ProviderID]
		if h != nil && h.inCooldown(now) {
			cooled = append(cooled, m)
		} else {
			active = append(active, m)
		}
	}
	healthSnap := make(map[string]ProviderHealth, len(members))
	for _, m := range members {
		if h, ok := g.reg.health[m.ProviderID]; ok {
			healthSnap[m.ProviderID] = *h
		}
	}
	g.reg.mu.RUnlock()

	rank := func(list []GroupMember) []string {
		if len(list) == 0 {
			return nil
		}
		out := make([]string, len(list))
		switch g.gs.spec.Strategy {
		case StrategyRotate:
			start := int(g.gs.rrIndex.Add(1)-1) % len(list)
			for i := range list {
				out[i] = list[(start+i)%len(list)].ProviderID
			}
		case StrategyWeight:
			expanded := make([]string, 0, len(list)*2)
			for _, m := range list {
				w := m.Weight
				if w <= 0 {
					w = 1
				}
				for k := 0; k < w; k++ {
					expanded = append(expanded, m.ProviderID)
				}
			}
			start := int(g.gs.wtIndex.Add(1)-1) % len(expanded)
			seen := make(map[string]bool, len(list))
			idx := 0
			for i := 0; i < len(expanded) && idx < len(list); i++ {
				cand := expanded[(start+i)%len(expanded)]
				if !seen[cand] {
					seen[cand] = true
					out[idx] = cand
					idx++
				}
			}
		case StrategySmart:
			cp := make([]GroupMember, len(list))
			copy(cp, list)
			sort.SliceStable(cp, func(i, j int) bool {
				return smartScore(healthSnap[cp[i].ProviderID]) > smartScore(healthSnap[cp[j].ProviderID])
			})
			for i, m := range cp {
				out[i] = m.ProviderID
			}
		default: // StrategyOrder
			for i, m := range list {
				out[i] = m.ProviderID
			}
		}
		return out
	}

	res := rank(active)
	if len(cooled) > 0 {
		res = append(res, rank(cooled)...)
	}
	return res
}

func smartScore(h ProviderHealth) float64 {
	sr := h.successRate()
	lat := h.EWMALatency
	if lat <= 0 {
		lat = 100.0
	}
	// Higher score is better: weight success rate strongly, penalize latency.
	return sr*1000.0 - lat*0.2
}

// StartSession attempts each ranked member provider in order, falling back on StartSession errors.
func (g *GroupProvider) StartSession(ctx context.Context, sessionID string, onEvent func(vktypes.TranscriptEvent)) (vktypes.Session, error) {
	candidates := g.orderedCandidates()
	if len(candidates) == 0 {
		return nil, fmt.Errorf("pluginrt: group %q has no registered member providers", g.gs.spec.ID)
	}
	var lastErr error
	for _, id := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		p, ok := g.reg.Get(id)
		if !ok {
			continue
		}
		t0 := g.reg.nowFn()
		wrappedOnEvent := func(ev vktypes.TranscriptEvent) {
			if ev.Type == vktypes.EventFinal {
				lat := ev.LatencyMS
				if lat == 0 {
					lat = g.reg.nowFn().Sub(t0).Milliseconds()
				}
				g.reg.RecordSuccess(id, lat)
			} else if ev.Type == vktypes.EventError {
				g.reg.RecordFailure(id, ev.Retryable, g.gs.spec.BaseCooldown, g.gs.spec.MaxCooldown)
			}
			if onEvent != nil {
				onEvent(ev)
			}
		}
		sess, err := p.StartSession(ctx, sessionID, wrappedOnEvent)
		if err == nil {
			return sess, nil
		}
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return nil, err
		}
		g.reg.RecordFailure(id, true, g.gs.spec.BaseCooldown, g.gs.spec.MaxCooldown)
		lastErr = err
	}
	return nil, fmt.Errorf("pluginrt: all providers in group %q failed: %w", g.gs.spec.ID, lastErr)
}
