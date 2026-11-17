package router

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/luoyeETH/routevcr/internal/protocol"
)

var (
	// ErrFirstChunkStall indicates the upstream failed to deliver its first SSE event within FirstChunkTimeout.
	ErrFirstChunkStall = errors.New("upstream SSE stalled before first token")
	// ErrMidStreamStall indicates an active SSE stream went silent longer than IdleChunkTimeout.
	ErrMidStreamStall = errors.New("upstream SSE stalled mid-stream")
)

type sseResult struct {
	ev  protocol.SSEEvent
	err error
}

// StreamWatchdog monitors an upstream SSE stream for both time-to-first-token
// (TTFT) stalls and mid-stream inter-chunk stalls without leaking goroutines.
type StreamWatchdog struct {
	body              io.ReadCloser
	firstChunkTimeout time.Duration
	idleChunkTimeout  time.Duration

	results chan sseResult
	stopCh  chan struct{}
	doneCh  chan struct{}

	closeOnce sync.Once
	startedAt time.Time
	firstAt   time.Time
	chunks    int
}

// NewStreamWatchdog starts a leak-safe monitored SSE reader over body.
func NewStreamWatchdog(body io.ReadCloser, firstChunkTimeout, idleChunkTimeout time.Duration) *StreamWatchdog {
	if firstChunkTimeout <= 0 {
		firstChunkTimeout = 15 * time.Second
	}
	if idleChunkTimeout <= 0 {
		idleChunkTimeout = 10 * time.Second
	}
	w := &StreamWatchdog{
		body:              body,
		firstChunkTimeout: firstChunkTimeout,
		idleChunkTimeout:  idleChunkTimeout,
		results:           make(chan sseResult, 1),
		stopCh:            make(chan struct{}),
		doneCh:            make(chan struct{}),
		startedAt:         time.Now(),
	}
	go w.pump()
	return w
}

func (w *StreamWatchdog) pump() {
	defer close(w.doneCh)
	defer close(w.results)

	reader := protocol.NewSSEReader(w.body)
	for {
		ev, err := reader.Next()
		select {
		case w.results <- sseResult{ev: ev, err: err}:
		case <-w.stopCh:
			return
		}
		if err != nil {
			return
		}
	}
}

// Next reads the next SSE event, enforcing FirstChunkTimeout on chunk #0 and
// IdleChunkTimeout on all subsequent chunks.
func (w *StreamWatchdog) Next(ctx context.Context) (protocol.SSEEvent, error) {
	timeout := w.idleChunkTimeout
	stallErr := ErrMidStreamStall
	if w.chunks == 0 {
		timeout = w.firstChunkTimeout
		stallErr = ErrFirstChunkStall
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		_ = w.Close()
		return protocol.SSEEvent{}, ctx.Err()
	case <-timer.C:
		_ = w.Close()
		return protocol.SSEEvent{}, stallErr
	case res, ok := <-w.results:
		if !ok {
			return protocol.SSEEvent{}, io.EOF
		}
		if res.err != nil {
			return protocol.SSEEvent{}, res.err
		}
		if w.chunks == 0 {
			w.firstAt = time.Now()
		}
		w.chunks++
		return res.ev, nil
	}
}

// TTFT returns the measured time to first SSE event, or 0 if none was received.
func (w *StreamWatchdog) TTFT() time.Duration {
	if w.firstAt.IsZero() {
		return 0
	}
	return w.firstAt.Sub(w.startedAt)
}

// ChunksRead returns the count of SSE events successfully read before termination.
func (w *StreamWatchdog) ChunksRead() int {
	return w.chunks
}

// Close closes the underlying stream and waits briefly for the reader goroutine to exit.
func (w *StreamWatchdog) Close() error {
	var closeErr error
	w.closeOnce.Do(func() {
		close(w.stopCh)
		if w.body != nil {
			closeErr = w.body.Close()
		}
		<-w.doneCh
	})
	return closeErr
}

// IsStallError reports whether err was raised by the SSE stall watchdog.
func IsStallError(err error) bool {
	return errors.Is(err, ErrFirstChunkStall) || errors.Is(err, ErrMidStreamStall)
}
