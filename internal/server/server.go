package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luoyeETH/routevcr/internal/budget"
	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/protocol"
	"github.com/luoyeETH/routevcr/internal/router"
	"github.com/luoyeETH/routevcr/internal/telemetry"
	"github.com/luoyeETH/routevcr/internal/ui"
	"github.com/luoyeETH/routevcr/internal/vcr"
)

// Gateway is the HTTP inference proxy uniting routing, bidirectional protocol
// translation, budget circuit breakers, deterministic VCR, telemetry, and UI.
type Gateway struct {
	cfg           *config.Config
	router        *router.Router
	breaker       *budget.Breaker
	canon         *vcr.Canonicalizer
	cassettes     *vcr.Store
	replayer      *vcr.Replayer
	faults        *vcr.FaultInjector
	metrics       *telemetry.Registry
	traces        *telemetry.TraceStore
	otlp          *telemetry.OTLPExporter
	upstream      *upstreamClient
	mux           *http.ServeMux
	otlpWG        sync.WaitGroup
	closeOnce     sync.Once
}

// New constructs a Gateway from a validated Config.
func New(cfg *config.Config) (*Gateway, error) {
	if cfg == nil {
		return nil, errors.New("config cannot be nil")
	}
	otlpExp, err := telemetry.NewOTLPExporter(
		cfg.Telemetry.ServiceName,
		cfg.Telemetry.OTLPFile,
		cfg.Telemetry.OTLPEndpoint,
		cfg.Telemetry.OTLPHeaders,
	)
	if err != nil {
		return nil, err
	}

	g := &Gateway{
		cfg:       cfg,
		router:    router.New(cfg.Providers, cfg.Routes),
		breaker:   budget.NewBreaker(cfg.Budgets),
		canon:     vcr.NewCanonicalizer(cfg.VCR.MatchHeaders, cfg.VCR.StripHeaders, cfg.VCR.StripJSONFields),
		cassettes: vcr.NewStore(cfg.VCR.CassetteDir),
		replayer:  vcr.NewReplayer(cfg.VCR.IsInstantReplay(), cfg.VCR.ReplaySpeed),
		faults:    vcr.NewFaultInjector(cfg.VCR.HeaderFaultsEnabled(), cfg.VCR.Faults),
		metrics:   telemetry.NewRegistry(),
		traces:    telemetry.NewTraceStore(cfg.Telemetry.TraceBufferSize),
		otlp:      otlpExp,
		upstream:  newUpstreamClient(),
		mux:       http.NewServeMux(),
	}
	g.registerRoutes()
	return g, nil
}

// Handler returns the root http.Handler for the gateway.
func (g *Gateway) Handler() http.Handler {
	return g.mux
}

// Metrics returns the Prometheus registry for inspection or testing.
func (g *Gateway) Metrics() *telemetry.Registry { return g.metrics }

// Traces returns the in-memory ring-buffer trace store.
func (g *Gateway) Traces() *telemetry.TraceStore { return g.traces }

// Budgets returns the budget circuit breaker.
func (g *Gateway) Budgets() *budget.Breaker { return g.breaker }

// Router returns the active model router.
func (g *Gateway) Router() *router.Router { return g.router }

// Cassettes returns the VCR cassette store.
func (g *Gateway) Cassettes() *vcr.Store { return g.cassettes }

// Close waits for in-flight OTLP exports and flushes file handles cleanly.
func (g *Gateway) Close() error {
	var closeErr error
	g.closeOnce.Do(func() {
		g.otlpWG.Wait()
		if g.otlp != nil {
			closeErr = g.otlp.Close()
		}
	})
	return closeErr
}

// ListenAndServe runs an HTTP server with graceful shutdown when ctx is cancelled.
func (g *Gateway) ListenAndServe(ctx context.Context) error {
	srv := &http.Server{
		Addr:         g.cfg.Server.Listen,
		Handler:      g.Handler(),
		ReadTimeout:  g.cfg.Server.ReadTimeout.Std(),
		WriteTimeout: g.cfg.Server.WriteTimeout.Std(),
		IdleTimeout:  g.cfg.Server.IdleTimeout.Std(),
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		_ = g.Close()
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), g.cfg.Server.ShutdownTimeout.Std())
		defer cancel()
		shutErr := srv.Shutdown(shutCtx)
		closeErr := g.Close()
		if shutErr != nil {
			return shutErr
		}
		return closeErr
	}
}

func (g *Gateway) registerRoutes() {
	g.mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"vcr_mode": string(g.cfg.VCR.Mode),
		})
	})

	g.mux.HandleFunc("/v1/models", g.handleModels)
	g.mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		g.handleInference(w, r, protocol.FormatOpenAI)
	})
	g.mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		g.handleInference(w, r, protocol.FormatAnthropic)
	})

	metricsPath := g.cfg.Telemetry.MetricsPath
	if metricsPath == "" {
		metricsPath = "/metrics"
	}
	g.mux.Handle(metricsPath, g.metrics.Handler(g.refreshProviderGauges))

	if g.cfg.UI.IsEnabled() {
		ui.Register(g.mux, g.cfg.UI.Path, ui.DataSource{
			VCRMode:   func() string { return string(g.cfg.VCR.Mode) },
			Traces:    g.traces,
			Budgets:   g.breaker,
			Router:    g.router,
			Cassettes: g.cassettes,
		})
	}
}

func (g *Gateway) refreshProviderGauges() {
	for _, snap := range g.router.Snapshots() {
		val := 0.0
		if snap.Healthy {
			val = 1.0
		}
		g.metrics.SetGauge("routevcr_provider_healthy", map[string]string{
			"provider": snap.Name,
		}, val)
	}
}

func (g *Gateway) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	models := g.router.ProviderModels()
	data := make([]map[string]any, 0, len(models))
	now := time.Now().Unix()
	for _, m := range models {
		data = append(data, map[string]any{
			"id":       m,
			"object":   "model",
			"created":  now,
			"owned_by": "routevcr",
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"object": "list",
		"data":   data,
	})
}

type requestMeta struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

func (g *Gateway) handleInference(w http.ResponseWriter, r *http.Request, clientFormat protocol.Format) {
	if r.Method != http.MethodPost {
		writeClientError(w, clientFormat, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "only POST is supported")
		return
	}

	startedAt := time.Now().UTC()
	reqID := g.resolveRequestID(r)
	w.Header().Set(g.cfg.Server.RequestIDHeader, reqID)

	r.Body = http.MaxBytesReader(w, r.Body, g.cfg.Server.MaxBodyBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		writeClientError(w, clientFormat, http.StatusRequestEntityTooLarge, "invalid_request_error", "body_read_error", err.Error())
		return
	}

	var meta requestMeta
	if err := json.Unmarshal(rawBody, &meta); err != nil {
		writeClientError(w, clientFormat, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be valid JSON")
		return
	}

	virtualKey := extractVirtualKey(r.Header)
	sessionID := strings.TrimSpace(r.Header.Get("X-RouteVCR-Session"))
	canon := g.canon.Canonicalize(r.Method, r.URL.Path, r.Header, rawBody)

	trace := telemetry.TraceRecord{
		RequestID:    reqID,
		Timestamp:    startedAt,
		VirtualKey:   virtualKey,
		Session:      sessionID,
		Endpoint:     r.URL.Path,
		RequestModel: meta.Model,
		Stream:       meta.Stream,
		VCRMode:      string(g.cfg.VCR.Mode),
		CassetteKey:  canon.Key,
	}

	finalizeTrace := func() {
		trace.EndTime = time.Now().UTC()
		trace.LatencyMS = float64(trace.EndTime.Sub(startedAt).Microseconds()) / 1000.0
		g.recordTelemetry(trace)
	}

	// 1. Fault injection evaluation.
	faultSpec, hasFault := g.faults.Match(r.URL.Path, meta.Model, r.Header)
	if hasFault {
		trace.FaultInjected = faultSpec.Type
		if faultSpec.IsHTTPStatusFault() {
			trace.Status = vcr.WriteHTTPFault(w, clientFormat, *faultSpec)
			trace.Error = faultSpec.Message
			finalizeTrace()
			return
		}
	}

	// 2. Budget & rate-limit pre-flight atomic reservation.
	estInput := protocol.EstimateTokens(rawBody)
	res, budgetErr := g.breaker.Reserve(virtualKey, sessionID, meta.Model, estInput)
	if budgetErr != nil {
		var berr *budget.BudgetError
		if errors.As(budgetErr, &berr) {
			budget.ApplyRejectionHeaders(w.Header(), berr)
			g.metrics.IncCounter("routevcr_budget_rejections_total", map[string]string{
				"key":    virtualKey,
				"reason": berr.Reason,
			}, 1)
			trace.Status = http.StatusTooManyRequests
			trace.Error = berr.Message
			writeBudgetRejection(w, clientFormat, berr)
			finalizeTrace()
			return
		}
		trace.Status = http.StatusTooManyRequests
		trace.Error = budgetErr.Error()
		writeClientError(w, clientFormat, http.StatusTooManyRequests, "rate_limit_error", "budget_exceeded", budgetErr.Error())
		finalizeTrace()
		return
	}

	// 3. Offline VCR Replay mode.
	if g.cfg.VCR.Mode == config.VCRReplay {
		g.handleVCRReplay(w, r, clientFormat, canon, res, faultSpec, &trace)
		finalizeTrace()
		return
	}

	// 4. Resolve ordered healthy provider candidates.
	candidates, routeName, routeErr := g.router.Resolve(router.RouteRequest{
		Model:   meta.Model,
		Headers: r.Header,
	})
	trace.RouteName = routeName
	if routeErr != nil {
		g.breaker.Release(res)
		trace.Status = http.StatusServiceUnavailable
		trace.Error = routeErr.Error()
		writeClientError(w, clientFormat, http.StatusServiceUnavailable, "overloaded_error", "no_healthy_providers", routeErr.Error())
		finalizeTrace()
		return
	}

	// Apply synthetic latency-spike fault prior to upstream dispatch.
	if faultSpec != nil && faultSpec.Type == "latency-spike" {
		w.Header().Set("X-RouteVCR-Fault-Injected", "latency-spike")
		if err := vcr.ApplyDelay(r.Context(), faultSpec.Delay); err != nil {
			g.breaker.Release(res)
			trace.Status = 499
			trace.Error = err.Error()
			finalizeTrace()
			return
		}
	}

	// 5. Execute candidate failover loop.
	var lastErr error
	var lastStatus int
	var lastErrBody []byte

	for idx, cand := range candidates {
		upstreamFormat := providerFormat(cand.Provider.Type)
		translated := upstreamFormat != clientFormat

		outboundBody, err := prepareOutboundBody(clientFormat, upstreamFormat, rawBody, cand.Model)
		if err != nil {
			g.breaker.Release(res)
			trace.Status = http.StatusBadRequest
			trace.Error = err.Error()
			writeClientError(w, clientFormat, http.StatusBadRequest, "invalid_request_error", "translation_error", err.Error())
			finalizeTrace()
			return
		}

		attemptStart := time.Now()
		resp, err := g.upstream.do(r.Context(), cand.Provider, upstreamFormat, outboundBody, meta.Stream, reqID)
		if err != nil {
			g.router.RecordFailure(cand.Provider.Name, err.Error(), false)
			lastErr = err
			lastStatus = http.StatusBadGateway
			if idx+1 < len(candidates) {
				g.recordFailover(&trace, cand.Provider.Name, candidates[idx+1].Provider.Name, "transport_error")
				continue
			}
			break
		}

		// Retryable upstream status codes fail over to next candidate.
		if isRetryableStatus(resp.StatusCode) {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
			reason := fmt.Sprintf("http_%d", resp.StatusCode)
			g.router.RecordFailure(cand.Provider.Name, reason, false)
			lastStatus = resp.StatusCode
			lastErrBody = errBody
			lastErr = fmt.Errorf("upstream %s returned HTTP %d", cand.Provider.Name, resp.StatusCode)
			if idx+1 < len(candidates) {
				g.recordFailover(&trace, cand.Provider.Name, candidates[idx+1].Provider.Name, reason)
				continue
			}
			break
		}

		// Non-retryable 4xx upstream error: pass cleanly to client without penalizing provider health.
		if resp.StatusCode >= 400 {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
			_ = resp.Body.Close()
			g.breaker.Release(res)
			trace.Provider = cand.Provider.Name
			trace.ResolvedModel = cand.Model
			trace.Translated = translated
			trace.Status = resp.StatusCode
			trace.Error = fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-RouteVCR-Provider", cand.Provider.Name)
			w.Header().Set("X-RouteVCR-Model", cand.Model)
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(errBody)
			finalizeTrace()
			return
		}

		trace.Provider = cand.Provider.Name
		trace.ResolvedModel = cand.Model
		trace.Translated = translated

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		isSSE := meta.Stream && !strings.Contains(ct, "application/json")

		if !isSSE {
			g.handleNonStreamingResponse(w, resp, clientFormat, upstreamFormat, cand, canon, res, estInput, attemptStart, &trace)
			finalizeTrace()
			return
		}

		// Streaming SSE with pre-commit stall watchdog failover!
		retryNext, retryReason, streamErr := g.handleStreamingResponse(
			w, r, resp, clientFormat, upstreamFormat, cand, canon, res, estInput, faultSpec, attemptStart, &trace,
		)
		if retryNext {
			lastErr = streamErr
			lastStatus = http.StatusGatewayTimeout
			if idx+1 < len(candidates) {
				g.recordFailover(&trace, cand.Provider.Name, candidates[idx+1].Provider.Name, retryReason)
				continue
			}
			break
		}
		finalizeTrace()
		return
	}

	// All candidates exhausted.
	g.breaker.Release(res)
	if lastStatus == 0 {
		lastStatus = http.StatusBadGateway
	}
	trace.Status = lastStatus
	if lastErr != nil {
		trace.Error = lastErr.Error()
	}
	w.Header().Set("X-RouteVCR-Failovers", strconv.Itoa(trace.Failovers))
	if len(lastErrBody) > 0 && json.Valid(lastErrBody) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(lastStatus)
		_, _ = w.Write(lastErrBody)
	} else {
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		writeClientError(w, clientFormat, lastStatus, "upstream_error", "all_providers_failed", msg)
	}
	finalizeTrace()
}

func (g *Gateway) handleVCRReplay(
	w http.ResponseWriter,
	r *http.Request,
	clientFormat protocol.Format,
	canon vcr.CanonicalRequest,
	res *budget.Reservation,
	faultSpec *vcr.FaultSpec,
	trace *telemetry.TraceRecord,
) {
	c, err := g.cassettes.Load(canon.Key)
	if err != nil {
		g.breaker.Release(res)
		g.metrics.IncCounter("routevcr_vcr_events_total", map[string]string{"mode": "replay", "result": "miss"}, 1)
		trace.VCRStatus = "miss"
		trace.Status = http.StatusBadGateway
		trace.Error = fmt.Sprintf("vcr cassette miss for key %s", canon.Key)
		w.Header().Set("X-RouteVCR-VCR", "miss")
		w.Header().Set("X-RouteVCR-Cassette", canon.Key)
		writeClientError(w, clientFormat, http.StatusBadGateway, "vcr_error", "cassette_miss",
			fmt.Sprintf("no recorded VCR cassette found for key %s (%s %s)", canon.Key, canon.Method, canon.Path))
		return
	}

	g.metrics.IncCounter("routevcr_vcr_events_total", map[string]string{"mode": "replay", "result": "hit"}, 1)
	trace.VCRStatus = "hit"
	trace.Provider = c.Provider
	trace.ResolvedModel = c.Model
	trace.RouteName = "vcr-replay"

	recModel := c.Model
	if recModel == "" {
		recModel = trace.RequestModel
	}
	reconciled := g.breaker.Reconcile(res, recModel, c.Response.Usage.InputTokens, c.Response.Usage.OutputTokens)
	budget.ApplyHeaders(w.Header(), reconciled)

	trace.InputTokens = reconciled.InputTokens
	trace.OutputTokens = reconciled.OutputTokens
	trace.TotalTokens = reconciled.InputTokens + reconciled.OutputTokens
	trace.CostUSD = reconciled.CostUSD
	trace.Status = c.Response.Status
	if trace.Status == 0 {
		trace.Status = http.StatusOK
	}

	_, replayErr := g.replayer.Replay(r.Context(), w, c, faultSpec)
	if replayErr != nil {
		trace.Error = replayErr.Error()
	}
}

func (g *Gateway) handleNonStreamingResponse(
	w http.ResponseWriter,
	resp *http.Response,
	clientFormat protocol.Format,
	upstreamFormat protocol.Format,
	cand router.Candidate,
	canon vcr.CanonicalRequest,
	res *budget.Reservation,
	estInput int64,
	attemptStart time.Time,
	trace *telemetry.TraceRecord,
) {
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		g.router.RecordFailure(cand.Provider.Name, err.Error(), false)
		g.breaker.Release(res)
		trace.Status = http.StatusBadGateway
		trace.Error = err.Error()
		writeClientError(w, clientFormat, http.StatusBadGateway, "upstream_error", "read_error", err.Error())
		return
	}

	var outBody []byte
	var usage protocol.Usage

	switch {
	case upstreamFormat == clientFormat:
		outBody = body
		usage = protocol.ExtractUsageFromBody(clientFormat, body)
	case upstreamFormat == protocol.FormatAnthropic && clientFormat == protocol.FormatOpenAI:
		outBody, usage, err = protocol.AnthropicResponseToOpenAI(body, cand.Model)
	case upstreamFormat == protocol.FormatOpenAI && clientFormat == protocol.FormatAnthropic:
		outBody, usage, err = protocol.OpenAIResponseToAnthropic(body, cand.Model)
	}
	if err != nil {
		g.router.RecordFailure(cand.Provider.Name, err.Error(), false)
		g.breaker.Release(res)
		trace.Status = http.StatusBadGateway
		trace.Error = err.Error()
		writeClientError(w, clientFormat, http.StatusBadGateway, "translation_error", "response_decode_error", err.Error())
		return
	}

	if usage.InputTokens == 0 && usage.OutputTokens == 0 {
		usage.InputTokens = estInput
		usage.OutputTokens = protocol.EstimateTokens(outBody)
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}

	g.router.RecordSuccess(cand.Provider.Name, time.Since(attemptStart))
	reconciled := g.breaker.Reconcile(res, cand.Model, usage.InputTokens, usage.OutputTokens)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-RouteVCR-Provider", cand.Provider.Name)
	w.Header().Set("X-RouteVCR-Model", cand.Model)
	w.Header().Set("X-RouteVCR-Route", cand.RouteName)
	w.Header().Set("X-RouteVCR-Failovers", strconv.Itoa(trace.Failovers))
	w.Header().Set("X-RouteVCR-VCR", string(g.cfg.VCR.Mode))
	if trace.Translated {
		w.Header().Set("X-RouteVCR-Translated", "true")
	}
	budget.ApplyHeaders(w.Header(), reconciled)

	if g.cfg.VCR.Mode == config.VCRRecord {
		cassette := &vcr.Cassette{
			Version:    "1",
			Key:        canon.Key,
			SHA256:     canon.SHA256,
			RecordedAt: time.Now().UTC(),
			Provider:   cand.Provider.Name,
			Model:      cand.Model,
			Request: vcr.RecordedRequest{
				Method:  canon.Method,
				Path:    canon.Path,
				Headers: canon.Headers,
				Body:    canon.CanonicalBody,
			},
			Response: vcr.RecordedResponse{
				Status:  resp.StatusCode,
				Headers: map[string]string{"Content-Type": "application/json"},
				IsSSE:   false,
				Usage:   usage,
			},
		}
		if json.Valid(outBody) {
			cassette.Response.Body = json.RawMessage(outBody)
		} else {
			cassette.Response.RawBody = string(outBody)
		}
		if err := g.cassettes.Save(cassette); err == nil {
			w.Header().Set("X-RouteVCR-Cassette", canon.Key)
			trace.VCRStatus = "recorded"
			g.metrics.IncCounter("routevcr_vcr_events_total", map[string]string{"mode": "record", "result": "saved"}, 1)
		}
	}

	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(outBody)

	trace.Status = resp.StatusCode
	trace.InputTokens = usage.InputTokens
	trace.OutputTokens = usage.OutputTokens
	trace.TotalTokens = usage.TotalTokens
	trace.CostUSD = reconciled.CostUSD
}

func (g *Gateway) handleStreamingResponse(
	w http.ResponseWriter,
	r *http.Request,
	resp *http.Response,
	clientFormat protocol.Format,
	upstreamFormat protocol.Format,
	cand router.Candidate,
	canon vcr.CanonicalRequest,
	res *budget.Reservation,
	estInput int64,
	faultSpec *vcr.FaultSpec,
	attemptStart time.Time,
	trace *telemetry.TraceRecord,
) (retryNext bool, retryReason string, streamErr error) {
	wd := router.NewStreamWatchdog(
		resp.Body,
		cand.Provider.FirstChunkTimeout.Std(),
		cand.Provider.IdleChunkTimeout.Std(),
	)
	defer wd.Close()

	// Pre-commit read: if the upstream stalls or fails before producing its first SSE event,
	// we have not written HTTP headers yet and can transparently fail over to the next candidate.
	firstEv, err := wd.Next(r.Context())
	if err != nil {
		isStall := router.IsStallError(err)
		g.router.RecordFailure(cand.Provider.Name, err.Error(), isStall)
		reason := "stream_error"
		if isStall {
			reason = "first_chunk_stall"
		}
		return true, reason, err
	}

	ttft := time.Since(attemptStart)
	trace.TTFTMS = float64(ttft.Microseconds()) / 1000.0
	g.metrics.ObserveHistogram("routevcr_ttft_seconds", map[string]string{
		"provider": cand.Provider.Name,
	}, ttft.Seconds())

	var translator protocol.StreamTranslator
	switch {
	case upstreamFormat == protocol.FormatAnthropic && clientFormat == protocol.FormatOpenAI:
		translator = protocol.NewAnthropicToOpenAIStreamTranslator(cand.Model)
	case upstreamFormat == protocol.FormatOpenAI && clientFormat == protocol.FormatAnthropic:
		translator = protocol.NewOpenAIToAnthropicStreamTranslator(cand.Model)
	default:
		translator = protocol.NewPassthroughStreamTracker(clientFormat)
	}

	// Commit SSE headers now that first upstream token is live.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-RouteVCR-Provider", cand.Provider.Name)
	w.Header().Set("X-RouteVCR-Model", cand.Model)
	w.Header().Set("X-RouteVCR-Route", cand.RouteName)
	w.Header().Set("X-RouteVCR-Failovers", strconv.Itoa(trace.Failovers))
	w.Header().Set("X-RouteVCR-VCR", string(g.cfg.VCR.Mode))
	if trace.Translated {
		w.Header().Set("X-RouteVCR-Translated", "true")
	}
	if g.cfg.VCR.Mode == config.VCRRecord {
		w.Header().Set("X-RouteVCR-Cassette", canon.Key)
	}
	if faultSpec != nil && faultSpec.Type == "truncated-stream" {
		w.Header().Set("X-RouteVCR-Fault-Injected", "truncated-stream")
	}
	w.WriteHeader(http.StatusOK)

	sw := protocol.NewSSEWriter(w)
	var recorded []vcr.RecordedChunk
	lastChunkAt := attemptStart
	clientChunks := 0

	emit := func(ev protocol.SSEEvent) error {
		if faultSpec != nil && faultSpec.Type == "truncated-stream" && clientChunks >= faultSpec.AfterChunks {
			return vcr.ErrFaultTruncatedStream
		}
		if err := sw.WriteEvent(ev); err != nil {
			return err
		}
		clientChunks++
		if g.cfg.VCR.Mode == config.VCRRecord {
			now := time.Now()
			deltaMS := now.Sub(lastChunkAt).Milliseconds()
			if deltaMS < 0 {
				deltaMS = 0
			}
			lastChunkAt = now
			recorded = append(recorded, vcr.RecordedChunk{
				DeltaMS: deltaMS,
				Event:   ev.Event,
				Data:    ev.Data,
				ID:      ev.ID,
			})
		}
		return nil
	}

	processIncoming := func(ev protocol.SSEEvent) error {
		outEvents, tErr := translator.TranslateEvent(ev)
		if tErr != nil {
			return tErr
		}
		for _, outEv := range outEvents {
			if err := emit(outEv); err != nil {
				return err
			}
		}
		return nil
	}

	var runErr error
	if err := processIncoming(firstEv); err != nil {
		runErr = err
	}

	for runErr == nil {
		ev, err := wd.Next(r.Context())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			runErr = err
			break
		}
		if err := processIncoming(ev); err != nil {
			runErr = err
			break
		}
	}

	if runErr == nil {
		for _, outEv := range translator.Flush() {
			if err := emit(outEv); err != nil {
				runErr = err
				break
			}
		}
	}

	usage := translator.Usage()
	if usage.InputTokens == 0 {
		usage.InputTokens = estInput
	}
	usage.TotalTokens = usage.InputTokens + usage.OutputTokens

	reconciled := g.breaker.Reconcile(res, cand.Model, usage.InputTokens, usage.OutputTokens)
	trace.InputTokens = usage.InputTokens
	trace.OutputTokens = usage.OutputTokens
	trace.TotalTokens = usage.TotalTokens
	trace.CostUSD = reconciled.CostUSD
	trace.Status = http.StatusOK

	if runErr != nil {
		if errors.Is(runErr, router.ErrMidStreamStall) {
			g.router.RecordFailure(cand.Provider.Name, runErr.Error(), true)
			trace.Error = runErr.Error()
			// Emit a structured SSE error frame so streaming clients terminate cleanly.
			errJSON := string(protocol.FormatErrorJSON(clientFormat, "stream_stall", "mid_stream_timeout", runErr.Error()))
			_ = sw.WriteEvent(protocol.SSEEvent{Event: "error", Data: errJSON})
		} else if errors.Is(runErr, vcr.ErrFaultTruncatedStream) {
			trace.Error = runErr.Error()
		} else {
			g.router.RecordFailure(cand.Provider.Name, runErr.Error(), false)
			trace.Error = runErr.Error()
		}
		return false, "", nil
	}

	g.router.RecordSuccess(cand.Provider.Name, time.Since(attemptStart))

	if g.cfg.VCR.Mode == config.VCRRecord && len(recorded) > 0 {
		cassette := &vcr.Cassette{
			Version:    "1",
			Key:        canon.Key,
			SHA256:     canon.SHA256,
			RecordedAt: time.Now().UTC(),
			Provider:   cand.Provider.Name,
			Model:      cand.Model,
			Request: vcr.RecordedRequest{
				Method:  canon.Method,
				Path:    canon.Path,
				Headers: canon.Headers,
				Body:    canon.CanonicalBody,
			},
			Response: vcr.RecordedResponse{
				Status:  http.StatusOK,
				Headers: map[string]string{"Content-Type": "text/event-stream"},
				IsSSE:   true,
				Chunks:  recorded,
				Usage:   usage,
			},
		}
		if err := g.cassettes.Save(cassette); err == nil {
			trace.VCRStatus = "recorded"
			g.metrics.IncCounter("routevcr_vcr_events_total", map[string]string{"mode": "record", "result": "saved"}, 1)
		}
	}
	return false, "", nil
}

func (g *Gateway) recordFailover(trace *telemetry.TraceRecord, from, to, reason string) {
	trace.Failovers++
	g.metrics.IncCounter("routevcr_failovers_total", map[string]string{
		"from_provider": from,
		"to_provider":   to,
		"reason":        reason,
	}, 1)
}

func (g *Gateway) recordTelemetry(rec telemetry.TraceRecord) {
	g.traces.Add(rec)

	provider := rec.Provider
	if provider == "" {
		provider = "none"
	}
	model := rec.ResolvedModel
	if model == "" {
		model = rec.RequestModel
	}
	g.metrics.IncCounter("routevcr_requests_total", map[string]string{
		"provider": provider,
		"model":    model,
		"endpoint": rec.Endpoint,
		"status":   strconv.Itoa(rec.Status),
		"vcr_mode": rec.VCRMode,
	}, 1)
	g.metrics.ObserveHistogram("routevcr_request_duration_seconds", map[string]string{
		"provider": provider,
		"endpoint": rec.Endpoint,
	}, rec.LatencyMS/1000.0)

	if rec.InputTokens > 0 {
		g.metrics.IncCounter("routevcr_tokens_total", map[string]string{
			"key":   rec.VirtualKey,
			"model": model,
			"type":  "input",
		}, float64(rec.InputTokens))
	}
	if rec.OutputTokens > 0 {
		g.metrics.IncCounter("routevcr_tokens_total", map[string]string{
			"key":   rec.VirtualKey,
			"model": model,
			"type":  "output",
		}, float64(rec.OutputTokens))
	}
	if rec.CostUSD > 0 {
		g.metrics.IncCounter("routevcr_spend_usd_total", map[string]string{
			"key":   rec.VirtualKey,
			"model": model,
		}, rec.CostUSD)
	}

	if g.otlp != nil && g.otlp.Enabled() {
		g.otlpWG.Add(1)
		go func(tr telemetry.TraceRecord) {
			defer g.otlpWG.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = g.otlp.Export(ctx, tr)
		}(rec)
	}
}

func (g *Gateway) resolveRequestID(r *http.Request) string {
	if existing := strings.TrimSpace(r.Header.Get(g.cfg.Server.RequestIDHeader)); existing != "" {
		return existing
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "rvcr_" + hex.EncodeToString(b)
}

func extractVirtualKey(h http.Header) string {
	if k := strings.TrimSpace(h.Get("X-RouteVCR-Key")); k != "" {
		return k
	}
	if auth := strings.TrimSpace(h.Get("Authorization")); auth != "" {
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			if tok := strings.TrimSpace(auth[7:]); tok != "" {
				return tok
			}
		}
		return auth
	}
	if k := strings.TrimSpace(h.Get("x-api-key")); k != "" {
		return k
	}
	return "anonymous"
}

func providerFormat(t config.ProviderType) protocol.Format {
	if t == config.ProviderAnthropic {
		return protocol.FormatAnthropic
	}
	return protocol.FormatOpenAI
}

func prepareOutboundBody(clientFmt, upstreamFmt protocol.Format, rawBody []byte, targetModel string) ([]byte, error) {
	switch {
	case clientFmt == upstreamFmt:
		return protocol.RewriteRequestModel(rawBody, targetModel)
	case clientFmt == protocol.FormatOpenAI && upstreamFmt == protocol.FormatAnthropic:
		return protocol.OpenAIRequestToAnthropic(rawBody, targetModel)
	case clientFmt == protocol.FormatAnthropic && upstreamFmt == protocol.FormatOpenAI:
		return protocol.AnthropicRequestToOpenAI(rawBody, targetModel)
	default:
		return rawBody, nil
	}
}

func isRetryableStatus(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusInternalServerError ||
		status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusGatewayTimeout
}

func writeClientError(w http.ResponseWriter, format protocol.Format, status int, errType, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(protocol.FormatErrorJSON(format, errType, code, msg))
}

func writeBudgetRejection(w http.ResponseWriter, format protocol.Format, berr *budget.BudgetError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	if format == protocol.FormatAnthropic {
		payload := map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "rate_limit_error",
				"message": berr.Message,
			},
			"budget": map[string]any{
				"reason":        berr.Reason,
				"limit_usd":     berr.LimitUSD,
				"used_usd":      berr.UsedUSD,
				"remaining_usd": berr.RemainingUSD,
				"tokens_used":   berr.TokensUsed,
			},
		}
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	payload := map[string]any{
		"error": map[string]any{
			"message": berr.Message,
			"type":    "budget_exceeded",
			"code":    berr.Reason,
		},
		"budget": map[string]any{
			"reason":        berr.Reason,
			"limit_usd":     berr.LimitUSD,
			"used_usd":      berr.UsedUSD,
			"remaining_usd": berr.RemainingUSD,
			"tokens_used":   berr.TokensUsed,
		},
	}
	_ = json.NewEncoder(w).Encode(payload)
}
