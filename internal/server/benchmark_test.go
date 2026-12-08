package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/protocol"
	"github.com/luoyeETH/routevcr/internal/server"
	"github.com/luoyeETH/routevcr/internal/vcr"
)

func BenchmarkProxyPassthrough(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-b","object":"chat.completion","created":1735689600,"model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`)
	}))
	defer upstream.Close()

	cfg := &config.Config{
		Providers: []config.ProviderConfig{{Name: "oai", Type: config.ProviderOpenAI, BaseURL: upstream.URL}},
		Budgets:   config.BudgetConfig{Default: &config.KeyBudgetPolicy{MaxUSD: 1_000_000}},
	}
	cfg.ApplyDefaults()
	gw, err := server.New(cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer gw.Close()

	payload := []byte(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"ping"}]}`)
	h := gw.Handler()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status %d", rec.Code)
		}
	}
}

func BenchmarkProxySSEStream(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sw := protocol.NewSSEWriter(w)
		_ = sw.WriteEvent(protocol.SSEEvent{Data: `{"id":"c1","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"role":"assistant","content":"hello "}}]}`})
		_ = sw.WriteEvent(protocol.SSEEvent{Data: `{"id":"c1","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"content":"world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":15,"completion_tokens":4,"total_tokens":19}}`})
		_ = sw.WriteEvent(protocol.SSEEvent{Data: `[DONE]`})
	}))
	defer upstream.Close()

	cfg := &config.Config{
		Providers: []config.ProviderConfig{{Name: "oai", Type: config.ProviderOpenAI, BaseURL: upstream.URL}},
	}
	cfg.ApplyDefaults()
	gw, err := server.New(cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer gw.Close()

	payload := []byte(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"ping"}]}`)
	h := gw.Handler()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status %d", rec.Code)
		}
	}
}

func BenchmarkProxyVCRReplaySSE(b *testing.B) {
	dir := b.TempDir()
	payload := []byte(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"replay-bench"}]}`)

	canon := vcr.NewCanonicalizer(nil, nil, []string{"user", "request_id"})
	cr := canon.Canonicalize(http.MethodPost, "/v1/chat/completions", nil, payload)
	store := vcr.NewStore(dir)
	if err := store.Save(&vcr.Cassette{
		Key:      cr.Key,
		SHA256:   cr.SHA256,
		Provider: "openai",
		Model:    "gpt-4o-mini",
		Request:  vcr.RecordedRequest{Method: cr.Method, Path: cr.Path, Body: json.RawMessage(cr.CanonicalBody)},
		Response: vcr.RecordedResponse{
			Status: http.StatusOK,
			IsSSE:  true,
			Chunks: []vcr.RecordedChunk{
				{DeltaMS: 10, Data: `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"fast "}}]}`},
				{DeltaMS: 10, Data: `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ci"},"finish_reason":"stop"}]}`},
				{DeltaMS: 0, Data: `[DONE]`},
			},
			Usage: protocol.Usage{InputTokens: 12, OutputTokens: 4, TotalTokens: 16},
		},
	}); err != nil {
		b.Fatal(err)
	}

	cfg := &config.Config{
		VCR: config.VCRConfig{Mode: config.VCRReplay, CassetteDir: dir},
	}
	cfg.ApplyDefaults()
	gw, err := server.New(cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer gw.Close()
	h := gw.Handler()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status %d", rec.Code)
		}
	}
}
