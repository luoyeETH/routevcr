package budget

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
)

func TestBudgetHardStopUSDAndReconciliation(t *testing.T) {
	// gpt-4o: $2.50 / 1M input, $10.00 / 1M output.
	// 1000 input + 500 output = $0.0025 + $0.0050 = $0.0075.
	b := NewBreaker(config.BudgetConfig{
		Keys: map[string]config.KeyBudgetPolicy{
			"agent-1": {
				MaxUSD:        0.01,
				SessionMaxUSD: 0.008,
			},
		},
	})

	res1, err := b.Reserve("agent-1", "sess-a", "gpt-4o", 1000)
	if err != nil {
		t.Fatalf("first Reserve failed: %v", err)
	}
	rec := b.Reconcile(res1, "gpt-4o", 1000, 500)
	if rec.CostUSD < 0.00749 || rec.CostUSD > 0.00751 {
		t.Fatalf("expected cost ~$0.0075, got %.6f", rec.CostUSD)
	}
	if rec.RemainingUSD < 0.00249 || rec.RemainingUSD > 0.00251 {
		t.Fatalf("expected remaining ~$0.0025, got %.6f", rec.RemainingUSD)
	}

	hdr := make(http.Header)
	ApplyHeaders(hdr, rec)
	if hdr.Get("X-RouteVCR-Budget-Remaining") != "0.002500" {
		t.Fatalf("unexpected X-RouteVCR-Budget-Remaining: %q", hdr.Get("X-RouteVCR-Budget-Remaining"))
	}

	// Second request in same session with 1000 input tokens ($0.0025) breaches session cap ($0.008).
	_, err = b.Reserve("agent-1", "sess-a", "gpt-4o", 1000)
	var berr *BudgetError
	if !errors.As(err, &berr) || berr.Reason != "session_usd_budget_exceeded" {
		t.Fatalf("expected session_usd_budget_exceeded, got %v", err)
	}

	// New session still obeys key cap ($0.01): 2000 input tokens ($0.005) exceeds remaining $0.0025.
	_, err = b.Reserve("agent-1", "sess-b", "gpt-4o", 2000)
	if !errors.As(err, &berr) || berr.Reason != "key_usd_budget_exceeded" {
		t.Fatalf("expected key_usd_budget_exceeded, got %v", err)
	}
}

func TestBudgetSlidingWindowRPMAndTPM(t *testing.T) {
	b := NewBreaker(config.BudgetConfig{
		Keys: map[string]config.KeyBudgetPolicy{
			"k-rate": {
				RPM: 2,
				TPM: 150,
			},
		},
	})
	now := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	b.SetClock(func() time.Time { return now })

	r1, err := b.Reserve("k-rate", "", "gpt-4o-mini", 60)
	if err != nil {
		t.Fatalf("r1 failed: %v", err)
	}
	b.Reconcile(r1, "gpt-4o-mini", 60, 40) // 100 tokens total

	// 60 more tokens would push TPM to 160 > 150.
	_, err = b.Reserve("k-rate", "", "gpt-4o-mini", 60)
	var berr *BudgetError
	if !errors.As(err, &berr) || berr.Reason != "tpm_limit_exceeded" {
		t.Fatalf("expected tpm_limit_exceeded, got %v", err)
	}

	// Smaller request fits within TPM (100 + 20 <= 150) and consumes RPM slot 2.
	r2, err := b.Reserve("k-rate", "", "gpt-4o-mini", 20)
	if err != nil {
		t.Fatalf("r2 failed: %v", err)
	}
	b.Reconcile(r2, "gpt-4o-mini", 20, 0)

	// Third request within 1 minute hits RPM=2.
	_, err = b.Reserve("k-rate", "", "gpt-4o-mini", 5)
	if !errors.As(err, &berr) || berr.Reason != "rpm_limit_exceeded" {
		t.Fatalf("expected rpm_limit_exceeded, got %v", err)
	}

	// Advance clock by 61s -> sliding window resets.
	now = now.Add(61 * time.Second)
	if _, err := b.Reserve("k-rate", "", "gpt-4o-mini", 50); err != nil {
		t.Fatalf("expected request allowed after sliding window reset, got %v", err)
	}
}

func TestBudgetConcurrentAtomicHardCap(t *testing.T) {
	// Exactly 10 requests of 100 tokens each should pass when MaxTokens = 1000.
	b := NewBreaker(config.BudgetConfig{
		Keys: map[string]config.KeyBudgetPolicy{
			"conc-key": {
				MaxTokens: 1000,
			},
		},
	})

	var allowed atomic.Int64
	var rejected atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := b.Reserve("conc-key", "", "gpt-4o-mini", 100)
			if err != nil {
				rejected.Add(1)
				return
			}
			allowed.Add(1)
			b.Reconcile(res, "gpt-4o-mini", 100, 0)
		}()
	}
	wg.Wait()

	if allowed.Load() != 10 {
		t.Fatalf("expected exactly 10 allowed reservations, got %d (rejected=%d)", allowed.Load(), rejected.Load())
	}
	if rejected.Load() != 30 {
		t.Fatalf("expected 30 rejections, got %d", rejected.Load())
	}
}
