package router

import (
	"sync"
	"time"
)

// CircuitState represents the health state of an upstream provider circuit breaker.
type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

// ProviderSnapshot is a thread-safe point-in-time view of provider health and EWMA latency.
type ProviderSnapshot struct {
	Name                string       `json:"name"`
	Type                string       `json:"type"`
	BaseURL             string       `json:"base_url"`
	CostTier            string       `json:"cost_tier"`
	Priority            int          `json:"priority"`
	State               CircuitState `json:"state"`
	Healthy             bool         `json:"healthy"`
	EWMALatencyMS       float64      `json:"ewma_latency_ms"`
	TotalRequests       int64        `json:"total_requests"`
	TotalFailures       int64        `json:"total_failures"`
	TotalStalls         int64        `json:"total_stalls"`
	ConsecutiveFailures int          `json:"consecutive_failures"`
	LastError           string       `json:"last_error,omitempty"`
	OpenUntil           *time.Time   `json:"open_until,omitempty"`
}

// HealthTracker maintains thread-safe EWMA latency metrics and circuit-breaker state
// for a single upstream provider.
type HealthTracker struct {
	mu               sync.Mutex
	alpha            float64
	failureThreshold int
	cooldown         time.Duration
	halfOpenMax      int

	state               CircuitState
	ewmaMS              float64
	hasLatencySample    bool
	totalRequests       int64
	totalFailures       int64
	totalStalls         int64
	consecutiveFailures int
	halfOpenInFlight    int
	openUntil           time.Time
	lastError           string
}

// NewHealthTracker creates a provider health tracker with EWMA smoothing and circuit breaking.
func NewHealthTracker(failureThreshold int, cooldown time.Duration, halfOpenMax int) *HealthTracker {
	if failureThreshold <= 0 {
		failureThreshold = 3
	}
	if cooldown <= 0 {
		cooldown = 30 * time.Second
	}
	if halfOpenMax <= 0 {
		halfOpenMax = 1
	}
	return &HealthTracker{
		alpha:            0.25,
		failureThreshold: failureThreshold,
		cooldown:         cooldown,
		halfOpenMax:      halfOpenMax,
		state:            CircuitClosed,
	}
}

// Allow reports whether a request may currently be dispatched to this provider.
func (h *HealthTracker) Allow(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	switch h.state {
	case CircuitClosed:
		return true
	case CircuitOpen:
		if !now.Before(h.openUntil) {
			h.state = CircuitHalfOpen
			h.halfOpenInFlight = 1
			return true
		}
		return false
	case CircuitHalfOpen:
		if h.halfOpenInFlight < h.halfOpenMax {
			h.halfOpenInFlight++
			return true
		}
		return false
	default:
		return true
	}
}

// RecordSuccess updates the EWMA latency and closes any half-open circuit.
func (h *HealthTracker) RecordSuccess(latency time.Duration, _ time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()

	ms := float64(latency.Microseconds()) / 1000.0
	if !h.hasLatencySample {
		h.ewmaMS = ms
		h.hasLatencySample = true
	} else {
		h.ewmaMS = h.alpha*ms + (1.0-h.alpha)*h.ewmaMS
	}

	h.totalRequests++
	h.consecutiveFailures = 0
	h.lastError = ""
	if h.state == CircuitHalfOpen {
		if h.halfOpenInFlight > 0 {
			h.halfOpenInFlight--
		}
		h.state = CircuitClosed
		h.openUntil = time.Time{}
	}
}

// RecordFailure registers a provider request error or SSE stall and trips the circuit
// breaker once consecutive failures reach FailureThreshold.
func (h *HealthTracker) RecordFailure(errMsg string, isStall bool, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.totalRequests++
	h.totalFailures++
	if isStall {
		h.totalStalls++
	}
	h.consecutiveFailures++
	h.lastError = errMsg

	if h.state == CircuitHalfOpen {
		if h.halfOpenInFlight > 0 {
			h.halfOpenInFlight--
		}
		h.state = CircuitOpen
		h.openUntil = now.Add(h.cooldown)
		return
	}

	if h.consecutiveFailures >= h.failureThreshold {
		h.state = CircuitOpen
		h.openUntil = now.Add(h.cooldown)
	}
}

// EWMALatencyMS returns the tracked EWMA latency in milliseconds and whether a sample exists.
func (h *HealthTracker) EWMALatencyMS() (float64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ewmaMS, h.hasLatencySample
}

// State returns the current circuit breaker state evaluated at now.
func (h *HealthTracker) State(now time.Time) CircuitState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state == CircuitOpen && !now.Before(h.openUntil) {
		return CircuitHalfOpen
	}
	return h.state
}

// Snapshot fills dynamic health metrics into a ProviderSnapshot.
func (h *HealthTracker) Snapshot(base ProviderSnapshot, now time.Time) ProviderSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()

	st := h.state
	if st == CircuitOpen && !now.Before(h.openUntil) {
		st = CircuitHalfOpen
	}
	base.State = st
	base.Healthy = st != CircuitOpen
	base.EWMALatencyMS = h.ewmaMS
	base.TotalRequests = h.totalRequests
	base.TotalFailures = h.totalFailures
	base.TotalStalls = h.totalStalls
	base.ConsecutiveFailures = h.consecutiveFailures
	base.LastError = h.lastError
	if st == CircuitOpen && !h.openUntil.IsZero() {
		t := h.openUntil
		base.OpenUntil = &t
	}
	return base
}
