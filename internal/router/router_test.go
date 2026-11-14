package router

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
)

func TestRouterEWMALatencyAndFallback(t *testing.T) {
	providers := []config.ProviderConfig{
		{
			Name:     "slow-p",
			Type:     config.ProviderOpenAI,
			BaseURL:  "http://slow.local",
			Priority: 10,
			CostTier: "balanced",
			CircuitBreaker: config.CircuitBreakerConfig{
				FailureThreshold: 2,
				Cooldown:         config.Duration(5 * time.Second),
				HalfOpenMax:      1,
			},
		},
		{
			Name:     "fast-p",
			Type:     config.ProviderAnthropic,
			BaseURL:  "http://fast.local",
			Priority: 20,
			CostTier: "cheap",
			CircuitBreaker: config.CircuitBreakerConfig{
				FailureThreshold: 2,
				Cooldown:         config.Duration(5 * time.Second),
				HalfOpenMax:      1,
			},
		},
	}
	routes := []config.RouteRule{
		{
			Name:     "latency-route",
			Match:    config.RouteMatch{Model: "auto-fast"},
			Strategy: config.StrategyEWMALatency,
			Targets: []config.RouteTarget{
				{Provider: "slow-p", Model: "gpt-4o-mini"},
				{Provider: "fast-p", Model: "claude-3-5-haiku-20241022"},
			},
		},
	}

	r := New(providers, routes)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r.SetClock(func() time.Time { return now })

	// Feed EWMA samples: fast-p is 25ms, slow-p is 450ms.
	r.RecordSuccess("slow-p", 450*time.Millisecond)
	r.RecordSuccess("fast-p", 25*time.Millisecond)

	cands, routeName, err := r.Resolve(RouteRequest{Model: "auto-fast"})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if routeName != "latency-route" {
		t.Fatalf("expected latency-route, got %q", routeName)
	}
	if len(cands) != 2 || cands[0].Provider.Name != "fast-p" {
		t.Fatalf("expected fast-p ranked first via EWMA, got %+v", cands)
	}

	// Trip fast-p circuit breaker after 2 consecutive failures.
	r.RecordFailure("fast-p", "upstream 500", false)
	r.RecordFailure("fast-p", "stream stall", true)

	cands, _, err = r.Resolve(RouteRequest{Model: "auto-fast"})
	if err != nil {
		t.Fatalf("Resolve after fast-p trip failed: %v", err)
	}
	if len(cands) != 1 || cands[0].Provider.Name != "slow-p" {
		t.Fatalf("expected failover to slow-p only while fast-p open, got %+v", cands)
	}

	// Trip slow-p as well -> ErrAllProvidersOpen.
	r.RecordFailure("slow-p", "timeout", false)
	r.RecordFailure("slow-p", "timeout", false)
	if _, _, err := r.Resolve(RouteRequest{Model: "auto-fast"}); !errors.Is(err, ErrAllProvidersOpen) {
		t.Fatalf("expected ErrAllProvidersOpen, got %v", err)
	}

	// Advance clock past cooldown -> half-open probe allowed!
	now = now.Add(6 * time.Second)
	cands, _, err = r.Resolve(RouteRequest{Model: "auto-fast"})
	if err != nil {
		t.Fatalf("expected half-open recovery after cooldown, got %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("expected both providers in half-open probe, got %d", len(cands))
	}
	r.RecordSuccess("fast-p", 20*time.Millisecond)
	snaps := r.Snapshots()
	for _, s := range snaps {
		if s.Name == "fast-p" && s.State != CircuitClosed {
			t.Fatalf("expected fast-p closed after successful half-open probe, got %s", s.State)
		}
	}
}

func TestRouterHeaderAndCostTierMatching(t *testing.T) {
	providers := []config.ProviderConfig{
		{Name: "p-cheap", Type: config.ProviderOpenAI, BaseURL: "http://c", CostTier: "cheap", Priority: 20},
		{Name: "p-premium", Type: config.ProviderAnthropic, BaseURL: "http://p", CostTier: "premium", Priority: 10},
	}
	routes := []config.RouteRule{
		{
			Name: "vip-header",
			Match: config.RouteMatch{
				Headers: map[string]string{"X-Env": "vip"},
			},
			Strategy: config.StrategyPriority,
			Targets:  []config.RouteTarget{{Provider: "p-premium", Model: "claude-sonnet-4-20250514"}},
			Fallback: []config.RouteTarget{{Provider: "p-cheap", Model: "gpt-4o-mini"}},
		},
		{
			Name:     "cost-first",
			Match:    config.RouteMatch{ModelPrefix: "gpt-"},
			Strategy: config.StrategyCostTier,
			Targets: []config.RouteTarget{
				{Provider: "p-premium"},
				{Provider: "p-cheap"},
			},
		},
	}

	r := New(providers, routes)
	hdr := make(http.Header)
	hdr.Set("X-Env", "vip")
	cands, name, err := r.Resolve(RouteRequest{Model: "gpt-4o", Headers: hdr})
	if err != nil || name != "vip-header" || cands[0].Provider.Name != "p-premium" || !cands[1].IsFallback {
		t.Fatalf("unexpected vip route resolution: name=%q err=%v cands=%+v", name, err, cands)
	}

	cands2, name2, err := r.Resolve(RouteRequest{Model: "gpt-4o-mini"})
	if err != nil || name2 != "cost-first" || cands2[0].Provider.Name != "p-cheap" {
		t.Fatalf("expected cost_tier strategy to pick p-cheap first: name=%q err=%v cands=%+v", name2, err, cands2)
	}
}
