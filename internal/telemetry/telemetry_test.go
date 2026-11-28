package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRegistryPrometheusFormat(t *testing.T) {
	reg := NewRegistry()
	reg.IncCounter("routevcr_requests_total", map[string]string{
		"provider": "openai-primary",
		"model":    "gpt-4o-mini",
		"status":   "200",
	}, 3)
	reg.ObserveHistogram("routevcr_request_duration_seconds", map[string]string{
		"provider": "openai-primary",
	}, 0.042)
	reg.SetGauge("routevcr_provider_healthy", map[string]string{"provider": "openai-primary"}, 1)

	var buf bytes.Buffer
	if err := reg.WritePrometheus(&buf); err != nil {
		t.Fatalf("WritePrometheus failed: %v", err)
	}
	out := buf.String()

	required := []string{
		`# TYPE routevcr_requests_total counter`,
		`routevcr_requests_total{model="gpt-4o-mini",provider="openai-primary",status="200"} 3`,
		`routevcr_request_duration_seconds_bucket{le="0.05",provider="openai-primary"} 1`,
		`routevcr_request_duration_seconds_bucket{le="+Inf",provider="openai-primary"} 1`,
		`routevcr_request_duration_seconds_count{provider="openai-primary"} 1`,
		`routevcr_provider_healthy{provider="openai-primary"} 1`,
	}
	for _, want := range required {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics output missing %q\nfull output:\n%s", want, out)
		}
	}
}

func TestTraceStoreRingBufferOrderAndWrap(t *testing.T) {
	store := NewTraceStore(3)
	for i := 1; i <= 5; i++ {
		store.Add(TraceRecord{RequestID: "req-" + string(rune('0'+i))})
	}
	if store.Len() != 3 {
		t.Fatalf("expected len 3, got %d", store.Len())
	}
	got := store.Recent(10)
	if len(got) != 3 || got[0].RequestID != "req-5" || got[1].RequestID != "req-4" || got[2].RequestID != "req-3" {
		t.Fatalf("unexpected ring buffer order: %+v", got)
	}
}

func TestOTLPExporterFileAndHTTP(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		receivedBody = buf.Bytes()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	outFile := filepath.Join(t.TempDir(), "otlp.jsonl")
	exp, err := NewOTLPExporter("routevcr-test", outFile, srv.URL, map[string]string{"X-OTLP": "ok"})
	if err != nil {
		t.Fatalf("NewOTLPExporter failed: %v", err)
	}
	defer exp.Close()

	now := time.Now().UTC()
	rec := TraceRecord{
		RequestID:     "req-123",
		Timestamp:     now,
		EndTime:       now.Add(15 * time.Millisecond),
		VirtualKey:    "agent-ci",
		Endpoint:      "/v1/chat/completions",
		RequestModel:  "gpt-4o-mini",
		ResolvedModel: "claude-3-5-haiku-20241022",
		Provider:      "anthropic-backup",
		Translated:    true,
		Stream:        true,
		VCRMode:       "record",
		Status:        200,
		LatencyMS:     15.0,
		InputTokens:   50,
		OutputTokens:  25,
		TotalTokens:   75,
		CostUSD:       0.00014,
	}

	if err := exp.Export(context.Background(), rec); err != nil {
		t.Fatalf("Export failed: %v", err)
	}
	if err := exp.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	fileBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read otlp file failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(fileBytes), &parsed); err != nil {
		t.Fatalf("invalid OTLP JSON in file: %v", err)
	}
	if _, ok := parsed["resourceSpans"]; !ok {
		t.Fatalf("missing resourceSpans in OTLP output")
	}
	if !strings.Contains(string(receivedBody), "gen_ai.usage.input_tokens") {
		t.Fatalf("HTTP OTLP payload missing gen_ai attributes: %s", receivedBody)
	}
}
