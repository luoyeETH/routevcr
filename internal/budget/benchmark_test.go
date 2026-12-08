package budget

import (
	"testing"

	"github.com/luoyeETH/routevcr/internal/config"
)

func BenchmarkBudgetReserveReconcile(b *testing.B) {
	breaker := NewBreaker(config.BudgetConfig{
		Keys: map[string]config.KeyBudgetPolicy{
			"bench-key": {MaxUSD: 1_000_000.0},
		},
	})

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := breaker.Reserve("bench-key", "sess-1", "gpt-4o-mini", 200)
		if err != nil {
			b.Fatal(err)
		}
		breaker.Reconcile(res, "gpt-4o-mini", 200, 100)
	}
}
