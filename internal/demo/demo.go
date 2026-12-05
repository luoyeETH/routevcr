package demo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/protocol"
	"github.com/luoyeETH/routevcr/internal/server"
)

// Options controls the self-contained local demo run.
type Options struct {
	Out           io.Writer
	KeepCassettes string
}

// Run executes an end-to-end local showcase demonstrating cross-protocol SSE
// translation, TTFT stall failover, deterministic offline VCR replay, fault
// injection, and hard USD budget circuit breaking — with zero external API keys.
func Run(opts Options) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}

	cassetteDir := opts.KeepCassettes
	if cassetteDir == "" {
		tmp, err := os.MkdirTemp("", "routevcr-demo-*")
		if err != nil {
			return fmt.Errorf("create temp cassette dir: %w", err)
		}
		defer os.RemoveAll(tmp)
		cassetteDir = tmp
	}

	fmt.Fprintln(out, "routevcr demo — single-binary multi-model router, budget breaker & SSE VCR")
	fmt.Fprintln(out, strings.Repeat("-", 74))

	// 1. Local mock OpenAI upstream that deliberately stalls on its first SSE call.
	var primaryCalls atomic.Int32
	openaiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := primaryCalls.Add(1)
		if n == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// Hold open past first_chunk_timeout to prove TTFT stall failover.
			select {
			case <-r.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-demo","object":"chat.completion","created":1735689600,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":800,"completion_tokens":400,"total_tokens":1200}}`)
	}))
	defer openaiUpstream.Close()

	// 2. Local mock Anthropic upstream emitting authentic Anthropic SSE text + tool_use.
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sw := protocol.NewSSEWriter(w)
		frames := []protocol.SSEEvent{
			{Event: "message_start", Data: `{"type":"message_start","message":{"id":"msg_demo_01","type":"message","role":"assistant","model":"claude-3-5-sonnet-20241022","content":[],"usage":{"input_tokens":64,"output_tokens":1}}}`},
			{Event: "content_block_start", Data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Failover succeeded via Anthropic. "}}`},
			{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Checking wallet status."}}`},
			{Event: "content_block_start", Data: `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_demo_1","name":"get_status","input":{}}}`},
			{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"service\":\"gateway\"}"}}`},
			{Event: "message_delta", Data: `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":28}}`},
			{Event: "message_stop", Data: `{"type":"message_stop"}`},
		}
		for _, f := range frames {
			_ = sw.WriteEvent(f)
		}
	}))
	defer anthropicUpstream.Close()

	// 3. Configure and start recording gateway.
	recCfg := &config.Config{
		Providers: []config.ProviderConfig{
			{
				Name:              "openai-primary",
				Type:              config.ProviderOpenAI,
				BaseURL:           openaiUpstream.URL,
				DefaultModel:      "gpt-4o",
				Models:            []string{"gpt-4o", "agent-smart"},
				Priority:          10,
				FirstChunkTimeout: config.Duration(80 * time.Millisecond),
				IdleChunkTimeout:  config.Duration(80 * time.Millisecond),
			},
			{
				Name:         "anthropic-backup",
				Type:         config.ProviderAnthropic,
				BaseURL:      anthropicUpstream.URL,
				DefaultModel: "claude-3-5-sonnet-20241022",
				Models:       []string{"claude-3-5-sonnet-20241022"},
				Priority:     20,
			},
		},
		Routes: []config.RouteRule{
			{
				Name:     "agent-resilient",
				Match:    config.RouteMatch{Model: "agent-smart"},
				Strategy: config.StrategyPriority,
				Targets:  []config.RouteTarget{{Provider: "openai-primary", Model: "gpt-4o"}},
				Fallback: []config.RouteTarget{{Provider: "anthropic-backup", Model: "claude-3-5-sonnet-20241022"}},
			},
		},
		Budgets: config.BudgetConfig{
			Keys: map[string]config.KeyBudgetPolicy{
				"agent-demo": {MaxUSD: 0.008},
			},
		},
		VCR: config.VCRConfig{
			Mode:        config.VCRRecord,
			CassetteDir: cassetteDir,
		},
	}
	recCfg.ApplyDefaults()
	if err := recCfg.Validate(); err != nil {
		return err
	}

	recGW, err := server.New(recCfg)
	if err != nil {
		return err
	}
	defer recGW.Close()
	recSrv := httptest.NewServer(recGW.Handler())
	defer recSrv.Close()

	// Step 1: OpenAI SSE call -> stalls on OpenAI primary -> fails over & translates via Anthropic -> records cassette.
	reqBody := `{"model":"agent-smart","stream":true,"messages":[{"role":"user","content":"Check service status"}],"tools":[{"type":"function","function":{"name":"get_status","parameters":{"type":"object","properties":{"service":{"type":"string"}}}}}]}`
	req1, _ := http.NewRequest(http.MethodPost, recSrv.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer agent-demo")

	t0 := time.Now()
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		return fmt.Errorf("step 1 request failed: %w", err)
	}
	recordedSSE, _ := io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	step1Dur := time.Since(t0)

	text1, tool1, chunks1 := parseOpenAISSE(recordedSSE)
	fmt.Fprintf(out, "[1/5] Live SSE Stall Failover + OpenAI->Anthropic Translation + VCR Record\n")
	fmt.Fprintf(out, "      status=%d provider=%s translated=%s failovers=%s cassette=%s (%s)\n",
		resp1.StatusCode,
		resp1.Header.Get("X-RouteVCR-Provider"),
		resp1.Header.Get("X-RouteVCR-Translated"),
		resp1.Header.Get("X-RouteVCR-Failovers"),
		resp1.Header.Get("X-RouteVCR-Cassette"),
		step1Dur.Round(time.Millisecond),
	)
	fmt.Fprintf(out, "      streamed: %d chunks | text=%q | tool=%s\n\n", chunks1, text1, tool1)

	// Step 4 prep (before closing upstreams): trigger hard USD budget breaker on agent-demo.
	// Request 1 spent ~$0.000612. Next non-streaming gpt-4o call returns 800 in + 400 out = $0.006000 -> total ~$0.006612.
	// Second non-streaming call reserves & exceeds $0.008 -> 429!
	budgetReq := `{"model":"gpt-4o","stream":false,"messages":[{"role":"user","content":"` + strings.Repeat("budget ", 120) + `"}]}`
	var budgetStatus int
	var budgetRemaining string
	var budgetReason string
	for attempt := 1; attempt <= 4; attempt++ {
		reqB, _ := http.NewRequest(http.MethodPost, recSrv.URL+"/v1/chat/completions", strings.NewReader(budgetReq))
		reqB.Header.Set("Content-Type", "application/json")
		reqB.Header.Set("Authorization", "Bearer agent-demo")
		respB, err := http.DefaultClient.Do(reqB)
		if err != nil {
			return err
		}
		_, _ = io.ReadAll(respB.Body)
		_ = respB.Body.Close()
		budgetStatus = respB.StatusCode
		budgetRemaining = respB.Header.Get("X-RouteVCR-Budget-Remaining")
		budgetReason = respB.Header.Get("X-RouteVCR-Budget-Reason")
		if budgetStatus == http.StatusTooManyRequests {
			break
		}
	}

	// Shut down BOTH mock upstreams to prove 100% offline VCR replay!
	openaiUpstream.Close()
	anthropicUpstream.Close()

	// Step 2: Boot pure-offline VCR replay gateway (zero upstream providers).
	replayCfg := &config.Config{
		VCR: config.VCRConfig{
			Mode:        config.VCRReplay,
			CassetteDir: cassetteDir,
		},
	}
	replayCfg.ApplyDefaults()
	if err := replayCfg.Validate(); err != nil {
		return err
	}
	replayGW, err := server.New(replayCfg)
	if err != nil {
		return err
	}
	defer replayGW.Close()
	replaySrv := httptest.NewServer(replayGW.Handler())
	defer replaySrv.Close()

	// Send semantically identical request with reordered keys & different auth header.
	reorderedBody := `{"tools":[{"function":{"parameters":{"properties":{"service":{"type":"string"}},"type":"object"},"name":"get_status"},"type":"function"}],"messages":[{"content":"Check service status","role":"user"}],"stream":true,"model":"agent-smart","user":"ephemeral-ci-run"}`
	req2, _ := http.NewRequest(http.MethodPost, replaySrv.URL+"/v1/chat/completions", strings.NewReader(reorderedBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer completely-different-ci-key")

	t1 := time.Now()
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		return fmt.Errorf("step 2 replay failed: %w", err)
	}
	replayedSSE, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	replayDur := time.Since(t1)

	identical := bytes.Equal(recordedSSE, replayedSSE)
	fmt.Fprintf(out, "[2/5] Offline Deterministic SSE VCR Replay (all upstreams shut down)\n")
	fmt.Fprintf(out, "      status=%d vcr=%s cassette=%s byte_identical=%v latency=%s\n\n",
		resp2.StatusCode,
		resp2.Header.Get("X-RouteVCR-VCR"),
		resp2.Header.Get("X-RouteVCR-Cassette"),
		identical,
		replayDur.Round(time.Microsecond),
	)
	if !identical {
		return fmt.Errorf("replay SSE output differed from recorded SSE output")
	}

	// Step 3: Deterministic Fault Injection (truncated-stream:2) against offline cassette.
	req3, _ := http.NewRequest(http.MethodPost, replaySrv.URL+"/v1/chat/completions", strings.NewReader(reorderedBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("X-RouteVCR-Fault", "truncated-stream:2")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		return fmt.Errorf("step 3 fault injection failed: %w", err)
	}
	truncSSE, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	_, _, truncChunks := parseOpenAISSE(truncSSE)
	fmt.Fprintf(out, "[3/5] Synthetic Fault Injection (X-RouteVCR-Fault: truncated-stream:2)\n")
	fmt.Fprintf(out, "      status=%d fault=%s chunks_emitted=%d/%d (stream cleanly truncated)\n\n",
		resp3.StatusCode,
		resp3.Header.Get("X-RouteVCR-Fault-Injected"),
		truncChunks,
		chunks1,
	)

	// Step 4: Print runaway-agent budget circuit breaker result.
	fmt.Fprintf(out, "[4/5] Runaway-Agent USD Budget Circuit Breaker (key=agent-demo, cap=$0.008)\n")
	fmt.Fprintf(out, "      status=%d reason=%s X-RouteVCR-Budget-Remaining=%s\n\n",
		budgetStatus, budgetReason, budgetRemaining,
	)

	// Step 5: Query Prometheus /metrics from recording gateway.
	mResp, err := http.Get(recSrv.URL + "/metrics")
	if err != nil {
		return err
	}
	metricsBytes, _ := io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()

	fmt.Fprintf(out, "[5/5] Prometheus Telemetry Snapshot (/metrics)\n")
	for _, line := range strings.Split(string(metricsBytes), "\n") {
		if strings.HasPrefix(line, "routevcr_failovers_total{") ||
			strings.HasPrefix(line, "routevcr_vcr_events_total{") ||
			strings.HasPrefix(line, "routevcr_budget_rejections_total{") {
			fmt.Fprintf(out, "      %s\n", line)
		}
	}
	fmt.Fprintln(out, strings.Repeat("-", 74))
	fmt.Fprintln(out, "Demo complete: zero external API keys used.")
	return nil
}

func parseOpenAISSE(raw []byte) (text string, toolSummary string, chunkCount int) {
	sr := protocol.NewSSEReader(bytes.NewReader(raw))
	var sb strings.Builder
	var toolName string
	var toolArgs strings.Builder
	for {
		ev, err := sr.Next()
		if err != nil {
			break
		}
		chunkCount++
		if ev.IsDone() {
			continue
		}
		var chunk protocol.OpenAIChatChunk
		if err := json.Unmarshal([]byte(ev.Data), &chunk); err == nil && len(chunk.Choices) > 0 {
			d := chunk.Choices[0].Delta
			sb.WriteString(d.Content)
			for _, tc := range d.ToolCalls {
				if tc.Function.Name != "" {
					toolName = tc.Function.Name
				}
				toolArgs.WriteString(tc.Function.Arguments)
			}
		}
	}
	if toolName != "" {
		toolSummary = fmt.Sprintf("%s(%s)", toolName, toolArgs.String())
	} else {
		toolSummary = "none"
	}
	return sb.String(), toolSummary, chunkCount
}
