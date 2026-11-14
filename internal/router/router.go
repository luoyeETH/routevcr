package router

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
)

var (
	// ErrNoMatchingProvider indicates no configured provider can handle the request.
	ErrNoMatchingProvider = errors.New("no matching upstream provider configured")
	// ErrAllProvidersOpen indicates every candidate provider currently has an open circuit breaker.
	ErrAllProvidersOpen = errors.New("all candidate upstream providers are currently unavailable (circuit open)")
)

// RouteRequest captures request attributes evaluated by the routing engine.
type RouteRequest struct {
	Model    string
	Headers  http.Header
	CostTier string
}

// Candidate represents an ordered upstream dispatch target for failover execution.
type Candidate struct {
	Provider   config.ProviderConfig
	Model      string
	IsFallback bool
	RouteName  string
}

type providerEntry struct {
	cfg    config.ProviderConfig
	health *HealthTracker
}

// Router evaluates declarative routing rules, ranks candidate providers using
// priority, EWMA latency, cost tier, or round-robin strategies, and enforces
// per-provider circuit breakers.
type Router struct {
	providers map[string]*providerEntry
	order     []string
	routes    []config.RouteRule
	rrCounter atomic.Uint64
	nowFn     func() time.Time
}

// New constructs a Router from declarative provider and route configurations.
func New(providers []config.ProviderConfig, routes []config.RouteRule) *Router {
	r := &Router{
		providers: make(map[string]*providerEntry, len(providers)),
		order:     make([]string, 0, len(providers)),
		routes:    routes,
		nowFn:     time.Now,
	}
	for _, p := range providers {
		r.providers[p.Name] = &providerEntry{
			cfg: p,
			health: NewHealthTracker(
				p.CircuitBreaker.FailureThreshold,
				p.CircuitBreaker.Cooldown.Std(),
				p.CircuitBreaker.HalfOpenMax,
			),
		}
		r.order = append(r.order, p.Name)
	}
	return r
}

// SetClock overrides the router's clock (used in deterministic tests).
func (r *Router) SetClock(fn func() time.Time) {
	if fn != nil {
		r.nowFn = fn
	}
}

// Resolve returns an ordered slice of healthy candidate providers for req plus the matched route name.
func (r *Router) Resolve(req RouteRequest) ([]Candidate, string, error) {
	now := r.nowFn()
	if req.CostTier == "" && req.Headers != nil {
		req.CostTier = strings.TrimSpace(req.Headers.Get("X-RouteVCR-Tier"))
	}

	var raw []Candidate
	matchedRoute := "default"

	if rule, ok := r.matchRule(req); ok {
		matchedRoute = rule.Name
		primaries := r.buildTargets(rule.Targets, req.Model, false, rule.Name)
		r.rankCandidates(primaries, rule.Strategy)
		fallbacks := r.buildTargets(rule.Fallback, req.Model, true, rule.Name)
		raw = deduplicateCandidates(append(primaries, fallbacks...))
	} else {
		raw = r.defaultCandidates(req)
	}

	if len(raw) == 0 {
		return nil, matchedRoute, ErrNoMatchingProvider
	}

	healthy := make([]Candidate, 0, len(raw))
	for _, c := range raw {
		entry := r.providers[c.Provider.Name]
		if entry != nil && entry.health.Allow(now) {
			healthy = append(healthy, c)
		}
	}
	if len(healthy) == 0 {
		return nil, matchedRoute, ErrAllProvidersOpen
	}
	return healthy, matchedRoute, nil
}

// RecordSuccess updates EWMA latency and health state for providerName.
func (r *Router) RecordSuccess(providerName string, latency time.Duration) {
	if entry, ok := r.providers[providerName]; ok {
		entry.health.RecordSuccess(latency, r.nowFn())
	}
}

// RecordFailure records an error or SSE stall against providerName's circuit breaker.
func (r *Router) RecordFailure(providerName, errMsg string, isStall bool) {
	if entry, ok := r.providers[providerName]; ok {
		entry.health.RecordFailure(errMsg, isStall, r.nowFn())
	}
}

// Snapshots returns point-in-time health and EWMA latency stats for all providers.
func (r *Router) Snapshots() []ProviderSnapshot {
	now := r.nowFn()
	out := make([]ProviderSnapshot, 0, len(r.order))
	for _, name := range r.order {
		e := r.providers[name]
		base := ProviderSnapshot{
			Name:     e.cfg.Name,
			Type:     string(e.cfg.Type),
			BaseURL:  e.cfg.BaseURL,
			CostTier: e.cfg.CostTier,
			Priority: e.cfg.Priority,
		}
		out = append(out, e.health.Snapshot(base, now))
	}
	return out
}

// ProviderModels lists declared models across configured providers for GET /v1/models.
func (r *Router) ProviderModels() []string {
	seen := make(map[string]struct{})
	var models []string
	add := func(m string) {
		if m == "" {
			return
		}
		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			models = append(models, m)
		}
	}
	for _, rule := range r.routes {
		if rule.Match.Model != "" {
			add(rule.Match.Model)
		}
	}
	for _, name := range r.order {
		p := r.providers[name].cfg
		add(p.DefaultModel)
		for _, m := range p.Models {
			add(m)
		}
	}
	sort.Strings(models)
	return models
}

func (r *Router) matchRule(req RouteRequest) (config.RouteRule, bool) {
	for _, rule := range r.routes {
		m := rule.Match
		if m.Model != "" && m.Model != "*" && req.Model != m.Model {
			continue
		}
		if m.ModelPrefix != "" && !strings.HasPrefix(req.Model, m.ModelPrefix) {
			continue
		}
		if m.CostTier != "" && !strings.EqualFold(req.CostTier, m.CostTier) {
			continue
		}
		if len(m.Headers) > 0 {
			allMatched := true
			for k, want := range m.Headers {
				if req.Headers == nil || req.Headers.Get(k) != want {
					allMatched = false
					break
				}
			}
			if !allMatched {
				continue
			}
		}
		return rule, true
	}
	return config.RouteRule{}, false
}

func (r *Router) buildTargets(targets []config.RouteTarget, reqModel string, isFallback bool, routeName string) []Candidate {
	out := make([]Candidate, 0, len(targets))
	for _, t := range targets {
		entry, ok := r.providers[t.Provider]
		if !ok {
			continue
		}
		model := t.Model
		if model == "" {
			model = reqModel
		}
		if model == "" {
			model = entry.cfg.DefaultModel
		}
		out = append(out, Candidate{
			Provider:   entry.cfg,
			Model:      model,
			IsFallback: isFallback,
			RouteName:  routeName,
		})
	}
	return out
}

func (r *Router) defaultCandidates(req RouteRequest) []Candidate {
	var matching []Candidate
	var all []Candidate
	for _, name := range r.order {
		p := r.providers[name].cfg
		if req.CostTier != "" && !strings.EqualFold(p.CostTier, req.CostTier) {
			continue
		}
		model := req.Model
		if model == "" {
			model = p.DefaultModel
		}
		cand := Candidate{
			Provider:  p,
			Model:     model,
			RouteName: "default",
		}
		all = append(all, cand)
		if providerSupportsModel(p, req.Model) {
			matching = append(matching, cand)
		}
	}
	selected := matching
	if len(selected) == 0 {
		selected = all
	}
	r.rankCandidates(selected, config.StrategyPriority)
	return selected
}

func providerSupportsModel(p config.ProviderConfig, model string) bool {
	if model == "" {
		return true
	}
	if p.DefaultModel == model {
		return true
	}
	for _, m := range p.Models {
		if m == model || m == "*" {
			return true
		}
	}
	return false
}

func (r *Router) rankCandidates(cands []Candidate, strategy config.RoutingStrategy) {
	if len(cands) <= 1 {
		return
	}
	switch strategy {
	case config.StrategyRoundRobin:
		offset := int(r.rrCounter.Add(1)-1) % len(cands)
		if offset > 0 {
			rotated := append(append([]Candidate{}, cands[offset:]...), cands[:offset]...)
			copy(cands, rotated)
		}
	case config.StrategyEWMALatency:
		sort.SliceStable(cands, func(i, j int) bool {
			li, hi := r.providers[cands[i].Provider.Name].health.EWMALatencyMS()
			lj, hj := r.providers[cands[j].Provider.Name].health.EWMALatencyMS()
			// Unmeasured providers are probed early so their latency is observed.
			if !hi && hj {
				return true
			}
			if hi && !hj {
				return false
			}
			if li != lj {
				return li < lj
			}
			return cands[i].Provider.Priority < cands[j].Provider.Priority
		})
	case config.StrategyCostTier:
		sort.SliceStable(cands, func(i, j int) bool {
			ti := costTierRank(cands[i].Provider.CostTier)
			tj := costTierRank(cands[j].Provider.CostTier)
			if ti != tj {
				return ti < tj
			}
			li, _ := r.providers[cands[i].Provider.Name].health.EWMALatencyMS()
			lj, _ := r.providers[cands[j].Provider.Name].health.EWMALatencyMS()
			if li != lj {
				return li < lj
			}
			return cands[i].Provider.Priority < cands[j].Provider.Priority
		})
	default: // StrategyPriority
		sort.SliceStable(cands, func(i, j int) bool {
			if cands[i].Provider.Priority != cands[j].Provider.Priority {
				return cands[i].Provider.Priority < cands[j].Provider.Priority
			}
			li, _ := r.providers[cands[i].Provider.Name].health.EWMALatencyMS()
			lj, _ := r.providers[cands[j].Provider.Name].health.EWMALatencyMS()
			return li < lj
		})
	}
}

func costTierRank(tier string) int {
	switch strings.ToLower(tier) {
	case "cheap":
		return 0
	case "balanced":
		return 1
	case "premium":
		return 2
	default:
		return 1
	}
}

func deduplicateCandidates(in []Candidate) []Candidate {
	seen := make(map[string]struct{}, len(in))
	out := make([]Candidate, 0, len(in))
	for _, c := range in {
		key := c.Provider.Name + "::" + c.Model
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, c)
	}
	return out
}
