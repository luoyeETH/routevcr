package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/protocol"
	"github.com/luoyeETH/routevcr/internal/server"
)

func mockOpenAIUpstream(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		var req protocol.OpenAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			resp := protocol.OpenAIChatResponse{
				ID:      "chatcmpl-mock-1",
				Object:  "chat.completion",
				Created: 1735689600,
				Model:   req.Model,
				Choices: []protocol.OpenAIChoice{{
					Index: 0,
					Message: protocol.OpenAIMessage{
						Role:    "assistant",
						Content: json.RawMessage(`"OpenAI reply"`),
						ToolCalls: []protocol.OpenAIToolCall{{
							ID:   "call_oai_1",
							Type: "function",
							Function: protocol.OpenAIToolCallFunction{
								Name:      "fetch_price",
								Arguments: `{"asset":"ETH"}`,
							},
						}},
					},
					FinishReason: "tool_calls",
				}},
				Usage: &protocol.OpenAIUsage{PromptTokens: 40, CompletionTokens: 15, TotalTokens: 55},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sw := protocol.NewSSEWriter(w)
		idx := 0
		finish := "tool_calls"
		chunks := []protocol.OpenAIChatChunk{
			{
				ID: "chatcmpl-stream-1", Object: "chat.completion.chunk", Created: 1735689600, Model: req.Model,
				Choices: []protocol.OpenAIChunkChoice{{Index: 0, Delta: protocol.OpenAIChunkDelta{Role: "assistant", Content: "Stream "}}},
			},
			{
				ID: "chatcmpl-stream-1", Object: "chat.completion.chunk", Created: 1735689600, Model: req.Model,
				Choices: []protocol.OpenAIChunkChoice{{Index: 0, Delta: protocol.OpenAIChunkDelta{
					ToolCalls: []protocol.OpenAIToolCall{{
						Index: &idx, ID: "call_s1", Type: "function",
						Function: protocol.OpenAIToolCallFunction{Name: "fetch_price", Arguments: `{"asset":"ETH"}`},
					}},
				}}},
			},
			{
				ID: "chatcmpl-stream-1", Object: "chat.completion.chunk", Created: 1735689600, Model: req.Model,
				Choices: []protocol.OpenAIChunkChoice{{Index: 0, FinishReason: &finish}},
				Usage:   &protocol.OpenAIUsage{PromptTokens: 45, CompletionTokens: 20, TotalTokens: 65},
			},
		}
		for _, ch := range chunks {
			b, _ := json.Marshal(ch)
			_ = sw.WriteEvent(protocol.SSEEvent{Data: string(b)})
		}
		_ = sw.WriteEvent(protocol.SSEEvent{Data: "[DONE]"})
	}))
}

func mockAnthropicUpstream(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		var req protocol.AnthropicMessagesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			resp := protocol.AnthropicMessagesResponse{
				ID:         "msg_mock_1",
				Type:       "message",
				Role:       "assistant",
				Model:      req.Model,
				StopReason: "tool_use",
				Content: []protocol.AnthropicContentBlock{
					{Type: "text", Text: "Anthropic reply"},
					{Type: "tool_use", ID: "toolu_ant_1", Name: "run_sql", Input: json.RawMessage(`{"limit":5}`)},
				},
				Usage: protocol.AnthropicUsage{InputTokens: 60, OutputTokens: 25},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sw := protocol.NewSSEWriter(w)
		frames := []protocol.SSEEvent{
			{Event: "message_start", Data: `{"type":"message_start","message":{"id":"msg_s1","type":"message","role":"assistant","model":"` + req.Model + `","content":[],"usage":{"input_tokens":55,"output_tokens":1}}}`},
			{Event: "content_block_start", Data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Claude streaming"}}`},
			{Event: "content_block_start", Data: `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_s1","name":"run_sql","input":{}}}`},
			{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"limit\":5}"}}`},
			{Event: "message_delta", Data: `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":22}}`},
			{Event: "message_stop", Data: `{"type":"message_stop"}`},
		}
		for _, f := range frames {
			_ = sw.WriteEvent(f)
		}
	}))
}

func startTestGateway(t *testing.T, cfg *config.Config) (*server.Gateway, *httptest.Server) {
	t.Helper()
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("invalid test config: %v", err)
	}
	gw, err := server.New(cfg)
	if err != nil {
		t.Fatalf("server.New failed: %v", err)
	}
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(func() {
		srv.Close()
		_ = gw.Close()
	})
	return gw, srv
}

func TestGatewayOpenAIAndAnthropicCrossProtocol(t *testing.T) {
	oaiUp := mockOpenAIUpstream(t, 0)
	defer oaiUp.Close()
	antUp := mockAnthropicUpstream(t, 0)
	defer antUp.Close()

	_, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{
			{Name: "openai", Type: config.ProviderOpenAI, BaseURL: oaiUp.URL, DefaultModel: "gpt-4o-mini"},
			{Name: "anthropic", Type: config.ProviderAnthropic, BaseURL: antUp.URL, DefaultModel: "claude-3-5-sonnet-20241022"},
		},
		Routes: []config.RouteRule{
			{
				Name:    "to-anthropic",
				Match:   config.RouteMatch{Model: "alias-claude"},
				Targets: []config.RouteTarget{{Provider: "anthropic", Model: "claude-3-5-sonnet-20241022"}},
			},
			{
				Name:    "to-openai",
				Match:   config.RouteMatch{Model: "alias-gpt"},
				Targets: []config.RouteTarget{{Provider: "openai", Model: "gpt-4o-mini"}},
			},
		},
	})

	// 1. OpenAI client -> Anthropic upstream (non-streaming with tools).
	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"alias-claude","messages":[{"role":"user","content":"query"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-RouteVCR-Translated") != "true" {
		t.Fatalf("expected translated 200, got %d headers=%v body=%s", resp.StatusCode, resp.Header, body)
	}
	var oaiResp protocol.OpenAIChatResponse
	if err := json.Unmarshal(body, &oaiResp); err != nil {
		t.Fatal(err)
	}
	if len(oaiResp.Choices) != 1 || oaiResp.Choices[0].FinishReason != "tool_calls" || oaiResp.Choices[0].Message.ToolCalls[0].Function.Name != "run_sql" {
		t.Fatalf("unexpected OpenAI<-Anthropic translated response: %+v", oaiResp)
	}

	// 2. OpenAI client -> Anthropic upstream (SSE streaming with tools).
	resp2, err := http.Post(srv.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"alias-claude","stream":true,"messages":[{"role":"user","content":"query"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	sseBytes, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if !strings.Contains(string(sseBytes), "Claude streaming") || !strings.Contains(string(sseBytes), "run_sql") || !strings.Contains(string(sseBytes), "[DONE]") {
		t.Fatalf("unexpected OpenAI<-Anthropic SSE output:\n%s", sseBytes)
	}

	// 3. Anthropic client -> OpenAI upstream (non-streaming + SSE streaming with tools).
	resp3, err := http.Post(srv.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"alias-gpt","max_tokens":128,"messages":[{"role":"user","content":"price"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	antBody, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	var antResp protocol.AnthropicMessagesResponse
	if err := json.Unmarshal(antBody, &antResp); err != nil {
		t.Fatal(err)
	}
	if antResp.StopReason != "tool_use" || len(antResp.Content) != 2 || antResp.Content[1].Name != "fetch_price" {
		t.Fatalf("unexpected Anthropic<-OpenAI translated response: %+v", antResp)
	}

	resp4, err := http.Post(srv.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"alias-gpt","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"price"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	antSSE, _ := io.ReadAll(resp4.Body)
	_ = resp4.Body.Close()
	if !strings.Contains(string(antSSE), "event: message_start") || !strings.Contains(string(antSSE), "fetch_price") || !strings.Contains(string(antSSE), "event: message_stop") {
		t.Fatalf("unexpected Anthropic<-OpenAI SSE output:\n%s", antSSE)
	}
}

func TestGatewayEWMALatencyRouting(t *testing.T) {
	slowUp := mockOpenAIUpstream(t, 60*time.Millisecond)
	defer slowUp.Close()
	fastUp := mockOpenAIUpstream(t, 0)
	defer fastUp.Close()

	_, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{
			{Name: "slow-oai", Type: config.ProviderOpenAI, BaseURL: slowUp.URL, Priority: 1},
			{Name: "fast-oai", Type: config.ProviderOpenAI, BaseURL: fastUp.URL, Priority: 2},
		},
		Routes: []config.RouteRule{{
			Name:     "ewma-auto",
			Match:    config.RouteMatch{Model: "smart"},
			Strategy: config.StrategyEWMALatency,
			Targets: []config.RouteTarget{
				{Provider: "slow-oai", Model: "gpt-4o-mini"},
				{Provider: "fast-oai", Model: "gpt-4o-mini"},
			},
		}},
	})

	// Warm up both providers (unmeasured providers are probed first), then verify fast-oai dominates.
	var fastWins int
	for i := 0; i < 6; i++ {
		resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json",
			strings.NewReader(`{"model":"smart","messages":[{"role":"user","content":"hi"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if i >= 2 && resp.Header.Get("X-RouteVCR-Provider") == "fast-oai" {
			fastWins++
		}
	}
	if fastWins != 4 {
		t.Fatalf("expected fast-oai to win all 4 post-warmup EWMA requests, won %d/4", fastWins)
	}
}

func TestGatewayFailoverHTTPAndTTFTStall(t *testing.T) {
	var mode atomic.Int32 // 0 = HTTP 500, 1 = SSE TTFT stall
	flakyUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 0 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"boom"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	}))
	defer flakyUp.Close()

	healthyAnt := mockAnthropicUpstream(t, 0)
	defer healthyAnt.Close()

	_, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{
			{
				Name:              "flaky-primary",
				Type:              config.ProviderOpenAI,
				BaseURL:           flakyUp.URL,
				FirstChunkTimeout: config.Duration(60 * time.Millisecond),
				CircuitBreaker:    config.CircuitBreakerConfig{FailureThreshold: 10, Cooldown: config.Duration(time.Second)},
			},
			{
				Name:    "anthropic-fallback",
				Type:    config.ProviderAnthropic,
				BaseURL: healthyAnt.URL,
			},
		},
		Routes: []config.RouteRule{{
			Name:     "resilient",
			Match:    config.RouteMatch{Model: "resilient"},
			Targets:  []config.RouteTarget{{Provider: "flaky-primary", Model: "gpt-4o"}},
			Fallback: []config.RouteTarget{{Provider: "anthropic-fallback", Model: "claude-3-5-sonnet-20241022"}},
		}},
	})

	// 1. HTTP 500 failover.
	resp1, err := http.Post(srv.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"resilient","messages":[{"role":"user","content":"ping"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if resp1.StatusCode != 200 || resp1.Header.Get("X-RouteVCR-Provider") != "anthropic-fallback" || resp1.Header.Get("X-RouteVCR-Failovers") != "1" {
		t.Fatalf("expected HTTP 500 failover to anthropic-fallback, got status=%d headers=%v", resp1.StatusCode, resp1.Header)
	}

	// 2. Pre-first-token SSE stall failover.
	mode.Store(1)
	resp2, err := http.Post(srv.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"resilient","stream":true,"messages":[{"role":"user","content":"ping"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	sseBody, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != 200 || resp2.Header.Get("X-RouteVCR-Provider") != "anthropic-fallback" || !strings.Contains(string(sseBody), "Claude streaming") {
		t.Fatalf("expected TTFT stall failover to anthropic-fallback, got status=%d headers=%v body=%s", resp2.StatusCode, resp2.Header, sseBody)
	}
}

func TestGatewayMidStreamStallWatchdog(t *testing.T) {
	midStallUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sw := protocol.NewSSEWriter(w)
		_ = sw.WriteEvent(protocol.SSEEvent{Data: `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"partial"}}]}`})
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	}))
	defer midStallUp.Close()

	gw, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{{
			Name:              "mid-stall",
			Type:              config.ProviderOpenAI,
			BaseURL:           midStallUp.URL,
			FirstChunkTimeout: config.Duration(200 * time.Millisecond),
			IdleChunkTimeout:  config.Duration(55 * time.Millisecond),
			CircuitBreaker:    config.CircuitBreakerConfig{FailureThreshold: 1, Cooldown: config.Duration(10 * time.Second)},
		}},
	})

	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if !strings.Contains(string(body), "partial") || !strings.Contains(string(body), "mid_stream_timeout") {
		t.Fatalf("expected partial chunk + structured mid_stream_timeout SSE error, got:\n%s", body)
	}

	// Circuit breaker should now be open after stall failure (threshold=1).
	snaps := gw.Router().Snapshots()
	if len(snaps) != 1 || snaps[0].TotalStalls != 1 || snaps[0].Healthy {
		t.Fatalf("expected provider stalled & circuit open, got %+v", snaps)
	}
}

func TestGatewayBudgetHardStop429AndHeaders(t *testing.T) {
	oaiUp := mockOpenAIUpstream(t, 0)
	defer oaiUp.Close()

	_, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{{Name: "oai", Type: config.ProviderOpenAI, BaseURL: oaiUp.URL}},
		Budgets: config.BudgetConfig{
			Keys: map[string]config.KeyBudgetPolicy{
				"tight-key": {MaxUSD: 0.0003}, // gpt-4o mock call costs 40*2.5/1e6 + 15*10/1e6 = $0.00025
			},
		},
	})

	makeReq := func() *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"`+strings.Repeat("cost ", 40)+`"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tight-key")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	r1 := makeReq()
	_, _ = io.ReadAll(r1.Body)
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("expected first call 200, got %d", r1.StatusCode)
	}
	if r1.Header.Get("X-RouteVCR-Budget-Remaining") == "" || r1.Header.Get("X-RouteVCR-Cost-USD") == "" {
		t.Fatalf("missing budget headers on 200 response: %v", r1.Header)
	}

	// Second call breaches $0.0003 hard cap -> 429 JSON.
	r2 := makeReq()
	b2, _ := io.ReadAll(r2.Body)
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on second call, got %d body=%s", r2.StatusCode, b2)
	}
	if r2.Header.Get("X-RouteVCR-Budget-Remaining") == "" || !strings.Contains(string(b2), "key_usd_budget_exceeded") {
		t.Fatalf("unexpected 429 budget payload: headers=%v body=%s", r2.Header, b2)
	}
}

func TestGatewayVCRRecordToOfflineReplayDeterminism(t *testing.T) {
	cassetteDir := t.TempDir()
	antUp := mockAnthropicUpstream(t, 0)

	// Record phase: OpenAI client -> Anthropic upstream (both JSON and SSE).
	_, recSrv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{{Name: "ant", Type: config.ProviderAnthropic, BaseURL: antUp.URL}},
		VCR:       config.VCRConfig{Mode: config.VCRRecord, CassetteDir: cassetteDir},
	})

	sseReq := `{"model":"claude-3-5-sonnet-20241022","stream":true,"messages":[{"role":"user","content":"determinism"}]}`
	respRec, err := http.Post(recSrv.URL+"/v1/chat/completions", "application/json", strings.NewReader(sseReq))
	if err != nil {
		t.Fatal(err)
	}
	recordedSSE, _ := io.ReadAll(respRec.Body)
	_ = respRec.Body.Close()
	if respRec.StatusCode != 200 || respRec.Header.Get("X-RouteVCR-Cassette") == "" {
		t.Fatalf("record failed: status=%d headers=%v", respRec.StatusCode, respRec.Header)
	}

	// Shut down mock upstream completely!
	antUp.Close()

	// Offline replay phase with zero configured providers.
	_, replaySrv := startTestGateway(t, &config.Config{
		VCR: config.VCRConfig{Mode: config.VCRReplay, CassetteDir: cassetteDir},
	})

	// Semantically identical request with shuffled JSON keys and volatile user field.
	shuffledReq := `{"messages":[{"content":"determinism","role":"user"}],"user":"ci-worker-7","stream":true,"model":"claude-3-5-sonnet-20241022"}`
	respRep, err := http.Post(replaySrv.URL+"/v1/chat/completions", "application/json", strings.NewReader(shuffledReq))
	if err != nil {
		t.Fatal(err)
	}
	replayedSSE, _ := io.ReadAll(respRep.Body)
	_ = respRep.Body.Close()

	if respRep.StatusCode != 200 || respRep.Header.Get("X-RouteVCR-VCR") != "replay" {
		t.Fatalf("replay failed: status=%d headers=%v", respRep.StatusCode, respRep.Header)
	}
	if !bytes.Equal(recordedSSE, replayedSSE) {
		t.Fatalf("replayed SSE bytes differed from recorded bytes:\nrec:\n%s\nrep:\n%s", recordedSSE, replayedSSE)
	}

	// Unrecorded request returns 502 cassette_miss.
	respMiss, err := http.Post(replaySrv.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"unknown","messages":[{"role":"user","content":"never recorded"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	missBody, _ := io.ReadAll(respMiss.Body)
	_ = respMiss.Body.Close()
	if respMiss.StatusCode != http.StatusBadGateway || !strings.Contains(string(missBody), "cassette_miss") {
		t.Fatalf("expected 502 cassette_miss, got %d body=%s", respMiss.StatusCode, missBody)
	}
}

func TestGatewayFaultInjectionModes(t *testing.T) {
	oaiUp := mockOpenAIUpstream(t, 0)
	defer oaiUp.Close()

	_, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{{Name: "oai", Type: config.ProviderOpenAI, BaseURL: oaiUp.URL}},
	})

	sendWithFault := func(fault, body string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-RouteVCR-Fault", fault)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, string(b)
	}

	r429, _ := sendWithFault("429", `{"model":"gpt-4o-mini","messages":[]}`)
	if r429.StatusCode != 429 || r429.Header.Get("X-RouteVCR-Fault-Injected") != "429" {
		t.Fatalf("expected injected 429, got %d", r429.StatusCode)
	}

	r500, _ := sendWithFault("500", `{"model":"gpt-4o-mini","messages":[]}`)
	if r500.StatusCode != 500 {
		t.Fatalf("expected injected 500, got %d", r500.StatusCode)
	}

	rTrunc, bTrunc := sendWithFault("truncated-stream:1", `{"model":"gpt-4o-mini","stream":true,"messages":[]}`)
	if rTrunc.StatusCode != 200 || strings.Contains(bTrunc, "[DONE]") {
		t.Fatalf("expected truncated stream without [DONE], got status=%d body=%s", rTrunc.StatusCode, bTrunc)
	}

	start := time.Now()
	rLat, _ := sendWithFault("latency-spike:40ms", `{"model":"gpt-4o-mini","messages":[]}`)
	if rLat.StatusCode != 200 || time.Since(start) < 35*time.Millisecond {
		t.Fatalf("expected latency spike >=35ms, got status=%d dur=%v", rLat.StatusCode, time.Since(start))
	}
}

func TestGatewayTelemetryOTLPAndUI(t *testing.T) {
	oaiUp := mockOpenAIUpstream(t, 0)
	defer oaiUp.Close()
	otlpPath := filepath.Join(t.TempDir(), "spans.jsonl")

	gw, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{{Name: "oai", Type: config.ProviderOpenAI, BaseURL: oaiUp.URL, DefaultModel: "gpt-4o-mini"}},
		Telemetry: config.TelemetryConfig{OTLPFile: otlpPath},
	})

	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	// Check /metrics, /v1/models, /healthz, /ui, /api/traces.
	for _, path := range []string{"/healthz", "/v1/models", "/metrics", "/ui", "/api/traces", "/api/budgets", "/api/providers", "/api/cassettes"} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("GET %s returned %d: %s", path, r.StatusCode, b)
		}
		if path == "/metrics" && !strings.Contains(string(b), "routevcr_requests_total") {
			t.Fatalf("missing routevcr_requests_total in /metrics")
		}
	}

	// Close gateway to flush async OTLP writer and validate exported OTLP JSON.
	if err := gw.Close(); err != nil {
		t.Fatalf("gw.Close failed: %v", err)
	}
	rawOTLP, err := os.ReadFile(otlpPath)
	if err != nil {
		t.Fatalf("read OTLP file failed: %v", err)
	}
	if !strings.Contains(string(rawOTLP), `"resourceSpans"`) || !strings.Contains(string(rawOTLP), `"gen_ai.usage.input_tokens"`) {
		t.Fatalf("unexpected OTLP JSONL content: %s", rawOTLP)
	}
}

func TestGatewayConcurrentStressRace(t *testing.T) {
	oaiUp := mockOpenAIUpstream(t, 0)
	defer oaiUp.Close()
	antUp := mockAnthropicUpstream(t, 0)
	defer antUp.Close()

	_, srv := startTestGateway(t, &config.Config{
		Providers: []config.ProviderConfig{
			{Name: "oai", Type: config.ProviderOpenAI, BaseURL: oaiUp.URL},
			{Name: "ant", Type: config.ProviderAnthropic, BaseURL: antUp.URL},
		},
		Routes: []config.RouteRule{{
			Name:     "rr-mix",
			Match:    config.RouteMatch{Model: "mix"},
			Strategy: config.StrategyRoundRobin,
			Targets: []config.RouteTarget{
				{Provider: "oai", Model: "gpt-4o-mini"},
				{Provider: "ant", Model: "claude-3-5-haiku-20241022"},
			},
		}},
		Budgets: config.BudgetConfig{
			Default: &config.KeyBudgetPolicy{MaxUSD: 5.0},
		},
		VCR: config.VCRConfig{
			Mode:        config.VCRRecord,
			CassetteDir: t.TempDir(),
		},
	})

	const workers = 48
	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			stream := id%2 == 0
			body := `{"model":"mix","stream":false,"messages":[{"role":"user","content":"stress"}]}`
			if stream {
				body = `{"model":"mix","stream":true,"messages":[{"role":"user","content":"stress-sse"}]}`
			}
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer stress-key")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				errCh <- io.ErrUnexpectedEOF
			}
		}(i)
	}

	// Concurrent inspector reads while inference traffic is active.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			for _, ep := range []string{"/metrics", "/api/traces", "/api/budgets", "/api/providers"} {
				r, err := http.Get(srv.URL + ep)
				if err == nil {
					_, _ = io.ReadAll(r.Body)
					_ = r.Body.Close()
				}
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent stress error: %v", err)
	}
}
