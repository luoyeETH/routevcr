package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// OTLPExporter emits OpenTelemetry Trace JSON (OTLP/JSON) spans with gen_ai.*
// semantic attributes to a local JSONL file and/or an OTLP HTTP endpoint.
type OTLPExporter struct {
	serviceName string
	filePath    string
	endpoint    string
	headers     map[string]string
	client      *http.Client

	mu   sync.Mutex
	file *os.File
}

// NewOTLPExporter initializes an OTLP/JSON exporter. If neither filePath nor
// endpoint is set, Export becomes a zero-overhead no-op.
func NewOTLPExporter(serviceName, filePath, endpoint string, headers map[string]string) (*OTLPExporter, error) {
	if serviceName == "" {
		serviceName = "routevcr"
	}
	exp := &OTLPExporter{
		serviceName: serviceName,
		filePath:    filePath,
		endpoint:    endpoint,
		headers:     headers,
		client:      &http.Client{Timeout: 5 * time.Second},
	}
	if filePath != "" {
		if dir := filepath.Dir(filePath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create otlp dir: %w", err)
			}
		}
		f, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, fmt.Errorf("open otlp file %q: %w", filePath, err)
		}
		exp.file = f
	}
	return exp, nil
}

// Enabled reports whether at least one OTLP export sink is configured.
func (e *OTLPExporter) Enabled() bool {
	return e != nil && (e.file != nil || e.endpoint != "")
}

// Export converts rec into an OTLP/JSON ExportTraceServiceRequest payload and writes it to configured sinks.
func (e *OTLPExporter) Export(ctx context.Context, rec TraceRecord) error {
	if !e.Enabled() {
		return nil
	}
	payload, err := BuildOTLPJSON(e.serviceName, rec)
	if err != nil {
		return err
	}

	var firstErr error
	if e.file != nil {
		e.mu.Lock()
		_, err := e.file.Write(append(payload, '\n'))
		e.mu.Unlock()
		if err != nil {
			firstErr = err
		}
	}

	if e.endpoint != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(payload))
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			req.Header.Set("Content-Type", "application/json")
			for k, v := range e.headers {
				req.Header.Set(k, v)
			}
			resp, err := e.client.Do(req)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
			} else {
				_ = resp.Body.Close()
				if resp.StatusCode >= 300 && firstErr == nil {
					firstErr = fmt.Errorf("otlp endpoint returned status %d", resp.StatusCode)
				}
			}
		}
	}
	return firstErr
}

// Close flushes and closes any open OTLP JSONL file sink.
func (e *OTLPExporter) Close() error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.file != nil {
		err := e.file.Close()
		e.file = nil
		return err
	}
	return nil
}

// BuildOTLPJSON encodes a TraceRecord into OTLP Trace JSON format with gen_ai.* attributes.
func BuildOTLPJSON(serviceName string, rec TraceRecord) ([]byte, error) {
	start := rec.Timestamp
	if start.IsZero() {
		start = time.Now().UTC()
	}
	end := rec.EndTime
	if end.IsZero() || end.Before(start) {
		end = start.Add(time.Duration(rec.LatencyMS * float64(time.Millisecond)))
	}

	attrs := []map[string]any{
		otlpStringAttr("http.route", rec.Endpoint),
		otlpIntAttr("http.response.status_code", int64(rec.Status)),
		otlpStringAttr("gen_ai.system", rec.Provider),
		otlpStringAttr("gen_ai.request.model", rec.RequestModel),
		otlpStringAttr("gen_ai.response.model", rec.ResolvedModel),
		otlpIntAttr("gen_ai.usage.input_tokens", rec.InputTokens),
		otlpIntAttr("gen_ai.usage.output_tokens", rec.OutputTokens),
		otlpDoubleAttr("routevcr.cost_usd", rec.CostUSD),
		otlpStringAttr("routevcr.virtual_key", rec.VirtualKey),
		otlpStringAttr("routevcr.vcr_mode", rec.VCRMode),
		otlpIntAttr("routevcr.failovers", int64(rec.Failovers)),
		otlpBoolAttr("routevcr.translated", rec.Translated),
		otlpBoolAttr("routevcr.stream", rec.Stream),
	}
	if rec.Session != "" {
		attrs = append(attrs, otlpStringAttr("routevcr.session", rec.Session))
	}
	if rec.CassetteKey != "" {
		attrs = append(attrs, otlpStringAttr("routevcr.cassette_key", rec.CassetteKey))
	}
	if rec.FaultInjected != "" {
		attrs = append(attrs, otlpStringAttr("routevcr.fault_injected", rec.FaultInjected))
	}
	if rec.RequestID != "" {
		attrs = append(attrs, otlpStringAttr("routevcr.request_id", rec.RequestID))
	}

	statusCode := 1 // STATUS_CODE_OK
	statusMsg := ""
	if rec.Status >= 400 || rec.Error != "" {
		statusCode = 2 // STATUS_CODE_ERROR
		statusMsg = rec.Error
	}

	spanName := fmt.Sprintf("POST %s", rec.Endpoint)
	if rec.ResolvedModel != "" {
		spanName = fmt.Sprintf("chat %s", rec.ResolvedModel)
	}

	envelope := map[string]any{
		"resourceSpans": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []map[string]any{
						otlpStringAttr("service.name", serviceName),
					},
				},
				"scopeSpans": []map[string]any{
					{
						"scope": map[string]any{
							"name":    "github.com/luoyeETH/routevcr",
							"version": "0.1.0",
						},
						"spans": []map[string]any{
							{
								"traceId":           randomHex(16),
								"spanId":            randomHex(8),
								"name":              spanName,
								"kind":              2, // SPAN_KIND_SERVER
								"startTimeUnixNano": strconv.FormatInt(start.UnixNano(), 10),
								"endTimeUnixNano":   strconv.FormatInt(end.UnixNano(), 10),
								"attributes":        attrs,
								"status": map[string]any{
									"code":    statusCode,
									"message": statusMsg,
								},
							},
						},
					},
				},
			},
		},
	}

	return json.Marshal(envelope)
}

func otlpStringAttr(key, val string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": val}}
}

func otlpIntAttr(key string, val int64) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": strconv.FormatInt(val, 10)}}
}

func otlpDoubleAttr(key string, val float64) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"doubleValue": val}}
}

func otlpBoolAttr(key string, val bool) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"boolValue": val}}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
