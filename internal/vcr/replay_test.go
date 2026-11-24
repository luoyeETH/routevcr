package vcr

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/protocol"
)

func TestReplayerInstantAndScaledAndTruncatedFault(t *testing.T) {
	c := &Cassette{
		Key:      "0123456789abcdef0123456789abcdef",
		Provider: "openai-primary",
		Model:    "gpt-4o-mini",
		Response: RecordedResponse{
			Status: 200,
			IsSSE:  true,
			Chunks: []RecordedChunk{
				{DeltaMS: 30, Data: `{"choices":[{"delta":{"content":"A"}}]}`},
				{DeltaMS: 30, Data: `{"choices":[{"delta":{"content":"B"}}]}`},
				{DeltaMS: 30, Data: `[DONE]`},
			},
		},
	}

	// 1. Instant CI replay executes immediately and emits all 3 chunks.
	instant := NewReplayer(true, 0)
	rec1 := httptest.NewRecorder()
	start := time.Now()
	n, err := instant.Replay(context.Background(), rec1, c, nil)
	if err != nil {
		t.Fatalf("instant Replay failed: %v", err)
	}
	if n != 3 || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("expected 3 instant chunks quickly, got n=%d dur=%v", n, time.Since(start))
	}
	if rec1.Header().Get("X-RouteVCR-VCR") != "replay" {
		t.Fatalf("missing X-RouteVCR-VCR header")
	}

	// 2. Scaled replay (speed=2.0 -> 90ms / 2 = ~45ms).
	scaled := NewReplayer(false, 2.0)
	rec2 := httptest.NewRecorder()
	start2 := time.Now()
	n2, err := scaled.Replay(context.Background(), rec2, c, nil)
	if err != nil || n2 != 3 {
		t.Fatalf("scaled Replay failed: n=%d err=%v", n2, err)
	}
	if elapsed := time.Since(start2); elapsed < 35*time.Millisecond {
		t.Fatalf("expected scaled timing delay >=35ms, got %v", elapsed)
	}

	// 3. Truncated-stream fault stops cleanly after 1 chunk without [DONE].
	rec3 := httptest.NewRecorder()
	n3, err := instant.Replay(context.Background(), rec3, c, &FaultSpec{Type: "truncated-stream", AfterChunks: 1})
	if !errors.Is(err, ErrFaultTruncatedStream) {
		t.Fatalf("expected ErrFaultTruncatedStream, got %v", err)
	}
	if n3 != 1 || strings.Contains(rec3.Body.String(), "[DONE]") {
		t.Fatalf("expected truncated output after 1 chunk, got n=%d body=%q", n3, rec3.Body.String())
	}
}

func TestFaultInjectorRulesAndHeaders(t *testing.T) {
	fi := NewFaultInjector(true, []config.FaultRuleConfig{
		{
			Name:   "every-second-429",
			Type:   "429",
			Model:  "gpt-4o-mini",
			EveryN: 2,
		},
	})

	// Request 1 passes; Request 2 hits EveryN=2 rule.
	if _, hit := fi.Match("/v1/chat/completions", "gpt-4o-mini", nil); hit {
		t.Fatalf("expected request 1 not to hit EveryN=2 rule")
	}
	spec, hit := fi.Match("/v1/chat/completions", "gpt-4o-mini", nil)
	if !hit || spec.Type != "429" {
		t.Fatalf("expected request 2 to hit 429 fault, got hit=%v spec=%+v", hit, spec)
	}

	// Header fault overrides cleanly.
	hdr := make(http.Header)
	hdr.Set("X-RouteVCR-Fault", "latency-spike:25ms")
	spec2, hit2 := fi.Match("/v1/messages", "claude-3-5-haiku", hdr)
	if !hit2 || spec2.Type != "latency-spike" || spec2.Delay != 25*time.Millisecond {
		t.Fatalf("unexpected header fault: hit=%v spec=%+v", hit2, spec2)
	}

	// WriteHTTPFault formats wire-accurate Anthropic 429 JSON.
	rec := httptest.NewRecorder()
	status := WriteHTTPFault(rec, protocol.FormatAnthropic, FaultSpec{Type: "429", Message: "slow down"})
	if status != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), `"rate_limit_error"`) {
		t.Fatalf("unexpected anthropic fault response: status=%d body=%s", status, rec.Body.String())
	}
}
