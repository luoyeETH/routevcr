package telemetry

import (
	"sync"
	"time"
)

// TraceRecord captures end-to-end metadata for a single inference request handled by routevcr.
type TraceRecord struct {
	RequestID     string    `json:"request_id"`
	Timestamp     time.Time `json:"timestamp"`
	EndTime       time.Time `json:"end_time"`
	VirtualKey    string    `json:"virtual_key"`
	Session       string    `json:"session,omitempty"`
	Endpoint      string    `json:"endpoint"`
	RouteName     string    `json:"route_name"`
	RequestModel  string    `json:"request_model"`
	ResolvedModel string    `json:"resolved_model"`
	Provider      string    `json:"provider"`
	Translated    bool      `json:"translated"`
	Stream        bool      `json:"stream"`
	VCRMode       string    `json:"vcr_mode"`
	VCRStatus     string    `json:"vcr_status,omitempty"`
	CassetteKey   string    `json:"cassette_key,omitempty"`
	Failovers     int       `json:"failovers"`
	FaultInjected string    `json:"fault_injected,omitempty"`
	Status        int       `json:"status"`
	LatencyMS     float64   `json:"latency_ms"`
	TTFTMS        float64   `json:"ttft_ms,omitempty"`
	InputTokens   int64     `json:"input_tokens"`
	OutputTokens  int64     `json:"output_tokens"`
	TotalTokens   int64     `json:"total_tokens"`
	CostUSD       float64   `json:"cost_usd"`
	Error         string    `json:"error,omitempty"`
}

// TraceStore is a lock-safe fixed-capacity ring buffer of recent TraceRecords.
type TraceStore struct {
	mu    sync.RWMutex
	buf   []TraceRecord
	cap   int
	head  int
	count int
}

// NewTraceStore allocates a bounded ring buffer holding up to capacity traces.
func NewTraceStore(capacity int) *TraceStore {
	if capacity <= 0 {
		capacity = 500
	}
	return &TraceStore{
		buf: make([]TraceRecord, capacity),
		cap: capacity,
	}
}

// Add inserts a trace into the ring buffer, overwriting the oldest entry when full.
func (s *TraceStore) Add(rec TraceRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf[s.head] = rec
	s.head = (s.head + 1) % s.cap
	if s.count < s.cap {
		s.count++
	}
}

// Recent returns up to limit most recent traces ordered newest-first.
func (s *TraceStore) Recent(limit int) []TraceRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.count == 0 {
		return []TraceRecord{}
	}
	n := s.count
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]TraceRecord, 0, n)
	for i := 0; i < n; i++ {
		idx := (s.head - 1 - i + s.cap) % s.cap
		out = append(out, s.buf[idx])
	}
	return out
}

// Len returns the current number of stored traces.
func (s *TraceStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.count
}
