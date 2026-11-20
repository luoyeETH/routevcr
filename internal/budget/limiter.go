package budget

import (
	"sync"
	"time"
)

type tokenSample struct {
	ts     time.Time
	tokens int64
}

// SlidingWindowLimiter enforces per-minute RPM and TPM limits over a rolling window.
type SlidingWindowLimiter struct {
	mu       sync.Mutex
	window   time.Duration
	reqTimes []time.Time
	tokLog   []tokenSample
	tokSum   int64
}

// NewSlidingWindowLimiter creates a sliding-window limiter (default 1 minute).
func NewSlidingWindowLimiter(window time.Duration) *SlidingWindowLimiter {
	if window <= 0 {
		window = time.Minute
	}
	return &SlidingWindowLimiter{window: window}
}

func (l *SlidingWindowLimiter) pruneLocked(now time.Time) {
	cutoff := now.Add(-l.window)

	reqIdx := 0
	for reqIdx < len(l.reqTimes) && !l.reqTimes[reqIdx].After(cutoff) {
		reqIdx++
	}
	if reqIdx > 0 {
		l.reqTimes = append(l.reqTimes[:0], l.reqTimes[reqIdx:]...)
	}

	tokIdx := 0
	for tokIdx < len(l.tokLog) && !l.tokLog[tokIdx].ts.After(cutoff) {
		l.tokSum -= l.tokLog[tokIdx].tokens
		tokIdx++
	}
	if tokIdx > 0 {
		l.tokLog = append(l.tokLog[:0], l.tokLog[tokIdx:]...)
	}
	if l.tokSum < 0 {
		l.tokSum = 0
	}
}

// CheckAndConsume verifies RPM and TPM limits atomically under the limiter lock.
// Returns (allowed, reason, retryAfterSeconds).
func (l *SlidingWindowLimiter) CheckAndConsume(now time.Time, rpm int, tpm, estTokens int64) (bool, string, int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.pruneLocked(now)

	if rpm > 0 && len(l.reqTimes) >= rpm {
		retry := 1
		if len(l.reqTimes) > 0 {
			wait := l.reqTimes[0].Add(l.window).Sub(now)
			if s := int(wait.Seconds()) + 1; s > retry {
				retry = s
			}
		}
		return false, "rpm_limit_exceeded", retry
	}

	if tpm > 0 && l.tokSum+estTokens > tpm {
		retry := 1
		if len(l.tokLog) > 0 {
			wait := l.tokLog[0].ts.Add(l.window).Sub(now)
			if s := int(wait.Seconds()) + 1; s > retry {
				retry = s
			}
		}
		return false, "tpm_limit_exceeded", retry
	}

	l.reqTimes = append(l.reqTimes, now)
	if estTokens > 0 {
		l.tokLog = append(l.tokLog, tokenSample{ts: now, tokens: estTokens})
		l.tokSum += estTokens
	}
	return true, "", 0
}

// RecordDelta adds post-flight token reconciliation into the sliding TPM window.
func (l *SlidingWindowLimiter) RecordDelta(now time.Time, deltaTokens int64) {
	if deltaTokens == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	l.tokLog = append(l.tokLog, tokenSample{ts: now, tokens: deltaTokens})
	l.tokSum += deltaTokens
	if l.tokSum < 0 {
		l.tokSum = 0
	}
}

// Counts returns current rolling RPM and TPM totals at now.
func (l *SlidingWindowLimiter) Counts(now time.Time) (rpm int, tpm int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	return len(l.reqTimes), l.tokSum
}
