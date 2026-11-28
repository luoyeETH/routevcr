package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luoyeETH/routevcr/internal/budget"
	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/router"
	"github.com/luoyeETH/routevcr/internal/telemetry"
	"github.com/luoyeETH/routevcr/internal/vcr"
)

func TestUIAndInspectorAPIsOffline(t *testing.T) {
	traces := telemetry.NewTraceStore(10)
	traces.Add(telemetry.TraceRecord{RequestID: "req-ui-1", Provider: "openai", Status: 200})

	breaker := budget.NewBreaker(config.BudgetConfig{
		Keys: map[string]config.KeyBudgetPolicy{"demo-key": {MaxUSD: 1.0}},
	})
	rt := router.New([]config.ProviderConfig{
		{Name: "openai", Type: config.ProviderOpenAI, BaseURL: "http://127.0.0.1:9999", CostTier: "balanced", Priority: 10},
	}, nil)
	store := vcr.NewStore(t.TempDir())
	if err := store.Save(&vcr.Cassette{
		Key:      "abcdef0123456789abcdef0123456789",
		Provider: "openai",
		Model:    "gpt-4o-mini",
		Request:  vcr.RecordedRequest{Method: "POST", Path: "/v1/chat/completions", Body: json.RawMessage(`{}`)},
		Response: vcr.RecordedResponse{Status: 200, Body: json.RawMessage(`{"ok":true}`)},
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	Register(mux, "/ui", DataSource{
		VCRMode:   func() string { return "record" },
		Traces:    traces,
		Budgets:   breaker,
		Router:    rt,
		Cassettes: store,
	})

	// 1. Embedded SPA serves valid HTML with zero external CDN links.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "routevcr") {
		t.Fatalf("unexpected /ui response: status=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "https://") || strings.Contains(rec.Body.String(), "cdn.") {
		t.Fatalf("embedded UI must not reference external CDN URLs")
	}

	// 2. JSON API endpoints return structured data.
	for _, endpoint := range []string{"/api/health", "/api/traces", "/api/budgets", "/api/providers", "/api/cassettes", "/api/cassettes/abcdef0123456789abcdef0123456789"} {
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, httptest.NewRequest(http.MethodGet, endpoint, nil))
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", endpoint, r.Code, r.Body.String())
		}
		var obj map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &obj); err != nil {
			t.Fatalf("GET %s returned invalid JSON: %v", endpoint, err)
		}
	}
}
