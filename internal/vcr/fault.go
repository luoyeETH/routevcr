package vcr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
	"github.com/luoyeETH/routevcr/internal/protocol"
)

// ErrFaultTruncatedStream indicates a stream was intentionally truncated by a fault rule.
var ErrFaultTruncatedStream = errors.New("synthetic fault: truncated SSE stream")

// FaultSpec describes a single resolved fault action to inject into a request or stream.
type FaultSpec struct {
	Name        string
	Type        string
	AfterChunks int
	Delay       time.Duration
	Message     string
}

// IsHTTPStatusFault reports whether the fault terminates the request before upstream dispatch.
func (f FaultSpec) IsHTTPStatusFault() bool {
	return f.Type == "429" || f.Type == "500" || f.Type == "503"
}

type compiledFaultRule struct {
	cfg     config.FaultRuleConfig
	counter atomic.Int64
}

// FaultInjector evaluates per-request fault headers and declarative fault rules
// to deterministically test agent retry, fallback, and truncation recovery in CI.
type FaultInjector struct {
	allowHeaders bool
	rules        []*compiledFaultRule
}

// NewFaultInjector compiles declarative fault rules.
func NewFaultInjector(allowHeaders bool, rules []config.FaultRuleConfig) *FaultInjector {
	compiled := make([]*compiledFaultRule, 0, len(rules))
	for _, r := range rules {
		compiled = append(compiled, &compiledFaultRule{cfg: r})
	}
	return &FaultInjector{
		allowHeaders: allowHeaders,
		rules:        compiled,
	}
}

// Match checks whether the incoming request triggers a synthetic fault.
func (fi *FaultInjector) Match(path, model string, headers http.Header) (*FaultSpec, bool) {
	if fi == nil {
		return nil, false
	}

	if fi.allowHeaders && headers != nil {
		if raw := strings.TrimSpace(headers.Get("X-RouteVCR-Fault")); raw != "" {
			if spec, ok := ParseFaultHeader(raw); ok {
				return &spec, true
			}
		}
	}

	for _, r := range fi.rules {
		c := r.cfg
		if c.Path != "" && c.Path != path {
			continue
		}
		if c.Model != "" && c.Model != "*" && c.Model != model {
			continue
		}
		if c.HeaderKey != "" {
			if headers == nil || headers.Get(c.HeaderKey) != c.HeaderValue {
				continue
			}
		}
		hit := r.counter.Add(1)
		every := int64(c.EveryN)
		if every <= 0 {
			every = 1
		}
		if hit%every != 0 {
			continue
		}
		spec := FaultSpec{
			Name:        c.Name,
			Type:        c.Type,
			AfterChunks: c.AfterChunks,
			Delay:       c.Delay.Std(),
			Message:     c.Message,
		}
		normalizeFaultDefaults(&spec)
		return &spec, true
	}
	return nil, false
}

// ParseFaultHeader parses compact test header directives such as:
//   - "429", "500", "503"
//   - "truncated-stream" or "truncated-stream:2"
//   - "latency-spike" or "latency-spike:150ms"
func ParseFaultHeader(raw string) (FaultSpec, bool) {
	kind, arg, _ := strings.Cut(strings.TrimSpace(raw), ":")
	kind = strings.ToLower(strings.TrimSpace(kind))
	arg = strings.TrimSpace(arg)

	spec := FaultSpec{Name: "header", Type: kind}
	switch kind {
	case "429", "500", "503":
		if arg != "" {
			spec.Message = arg
		}
	case "truncated-stream":
		if arg != "" {
			if n, err := strconv.Atoi(arg); err == nil && n >= 0 {
				spec.AfterChunks = n
			}
		} else {
			spec.AfterChunks = 1
		}
	case "latency-spike":
		if arg != "" {
			if d, err := time.ParseDuration(arg); err == nil && d >= 0 {
				spec.Delay = d
			}
		}
	default:
		return FaultSpec{}, false
	}
	normalizeFaultDefaults(&spec)
	return spec, true
}

func normalizeFaultDefaults(spec *FaultSpec) {
	switch spec.Type {
	case "429":
		if spec.Message == "" {
			spec.Message = "synthetic 429 rate limit injected by routevcr fault injector"
		}
	case "500":
		if spec.Message == "" {
			spec.Message = "synthetic 500 upstream error injected by routevcr fault injector"
		}
	case "503":
		if spec.Message == "" {
			spec.Message = "synthetic 503 service unavailable injected by routevcr fault injector"
		}
	case "latency-spike":
		if spec.Delay <= 0 {
			spec.Delay = 150 * time.Millisecond
		}
	case "truncated-stream":
		if spec.AfterChunks < 0 {
			spec.AfterChunks = 0
		}
	}
}

// ApplyDelay pauses for a latency-spike fault while respecting context cancellation.
func ApplyDelay(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// WriteHTTPFault writes a wire-accurate error response for 429, 500, or 503 faults.
func WriteHTTPFault(w http.ResponseWriter, format protocol.Format, spec FaultSpec) int {
	status := http.StatusInternalServerError
	errType := "api_error"
	code := "synthetic_fault"
	switch spec.Type {
	case "429":
		status = http.StatusTooManyRequests
		errType = "rate_limit_error"
		code = "rate_limit_exceeded"
		w.Header().Set("Retry-After", "1")
	case "503":
		status = http.StatusServiceUnavailable
		errType = "overloaded_error"
		code = "service_unavailable"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-RouteVCR-Fault-Injected", spec.Type)
	w.WriteHeader(status)
	_, _ = w.Write(protocol.FormatErrorJSON(format, errType, code, fmt.Sprintf("%s", spec.Message)))
	return status
}
