package vcr

import (
	"context"
	"net/http"
	"time"

	"github.com/luoyeETH/routevcr/internal/protocol"
)

// Replayer deterministically serves recorded cassettes offline with configurable
// timing (instant CI mode or scaled SSE inter-chunk deltas) and optional fault injection.
type Replayer struct {
	instant bool
	speed   float64
}

// NewReplayer creates an offline cassette replayer.
// When instant is true (or speed <= 0), inter-chunk delays are skipped for fast CI runs.
func NewReplayer(instant bool, speed float64) *Replayer {
	return &Replayer{
		instant: instant,
		speed:   speed,
	}
}

// Replay writes a recorded cassette response (JSON or SSE stream) to w.
func (r *Replayer) Replay(ctx context.Context, w http.ResponseWriter, c *Cassette, fault *FaultSpec) (int, error) {
	if fault != nil && fault.Type == "latency-spike" {
		w.Header().Set("X-RouteVCR-Fault-Injected", "latency-spike")
		if err := ApplyDelay(ctx, fault.Delay); err != nil {
			return 0, err
		}
	}

	w.Header().Set("X-RouteVCR-VCR", "replay")
	w.Header().Set("X-RouteVCR-Cassette", c.Key)
	if c.Provider != "" {
		w.Header().Set("X-RouteVCR-Provider", c.Provider)
	}
	if c.Model != "" {
		w.Header().Set("X-RouteVCR-Model", c.Model)
	}
	for k, v := range c.Response.Headers {
		lk := http.CanonicalHeaderKey(k)
		if lk == "Content-Length" || lk == "Transfer-Encoding" {
			continue
		}
		w.Header().Set(k, v)
	}

	status := c.Response.Status
	if status <= 0 {
		status = http.StatusOK
	}

	if !c.Response.IsSSE {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		if len(c.Response.Body) > 0 {
			_, err := w.Write(c.Response.Body)
			return 0, err
		}
		_, err := w.Write([]byte(c.Response.RawBody))
		return 0, err
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	if fault != nil && fault.Type == "truncated-stream" {
		w.Header().Set("X-RouteVCR-Fault-Injected", "truncated-stream")
	}
	w.WriteHeader(status)

	sw := protocol.NewSSEWriter(w)
	chunksWritten := 0
	for _, chunk := range c.Response.Chunks {
		if fault != nil && fault.Type == "truncated-stream" && chunksWritten >= fault.AfterChunks {
			return chunksWritten, ErrFaultTruncatedStream
		}
		if !r.instant && r.speed > 0 && chunk.DeltaMS > 0 {
			delay := time.Duration(float64(chunk.DeltaMS)/r.speed) * time.Millisecond
			if err := ApplyDelay(ctx, delay); err != nil {
				return chunksWritten, err
			}
		}
		if err := sw.WriteEvent(protocol.SSEEvent{
			Event: chunk.Event,
			Data:  chunk.Data,
			ID:    chunk.ID,
		}); err != nil {
			return chunksWritten, err
		}
		chunksWritten++
	}
	return chunksWritten, nil
}
