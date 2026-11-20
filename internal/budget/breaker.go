package budget

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/luoyeETH/routevcr/internal/config"
)

// BudgetError is returned when a virtual key or session trips a hard spend/rate circuit breaker.
type BudgetError struct {
	Key           string
	Session       string
	Reason        string
	Message       string
	LimitUSD      float64
	UsedUSD       float64
	RemainingUSD  float64
	TokensUsed    int64
	TokensLimit   int64
	RetryAfterSec int
}

func (e *BudgetError) Error() string {
	return e.Message
}

// Reservation holds pre-flight reserved spend/token amounts that are reconciled
// once actual upstream usage is observed.
type Reservation struct {
	Key          string
	Session      string
	Model        string
	Policy       config.KeyBudgetPolicy
	HasPolicy    bool
	ReservedNano int64
	ReservedTok  int64
	keyLedger    *atomicLedger
	sessLedger   *atomicLedger
	limiter      *SlidingWindowLimiter
	reconciled   atomic.Bool
}

// ReconcileResult reports exact request cost and updated budget telemetry for response headers.
type ReconcileResult struct {
	CostUSD      float64
	UsedUSD      float64
	LimitUSD     float64
	RemainingUSD float64
	HasUSDLimit  bool
	TokensUsed   int64
	InputTokens  int64
	OutputTokens int64
}

// KeyBudgetSnapshot exposes current virtual-key spend and limit telemetry for UI/API.
type KeyBudgetSnapshot struct {
	Key           string  `json:"key"`
	UsedUSD       float64 `json:"used_usd"`
	LimitUSD      float64 `json:"limit_usd"`
	RemainingUSD  float64 `json:"remaining_usd"`
	HasUSDLimit   bool    `json:"has_usd_limit"`
	TokensUsed    int64   `json:"tokens_used"`
	TokensLimit   int64   `json:"tokens_limit"`
	Requests      int64   `json:"requests"`
	Rejections    int64   `json:"rejections"`
	CurrentRPM    int     `json:"current_rpm"`
	LimitRPM      int     `json:"limit_rpm"`
	CurrentTPM    int64   `json:"current_tpm"`
	LimitTPM      int64   `json:"limit_tpm"`
	Tripped       bool    `json:"tripped"`
}

type atomicLedger struct {
	spentNano  atomic.Int64
	tokensUsed atomic.Int64
	requests   atomic.Int64
	rejections atomic.Int64
}

// Breaker enforces lock-free atomic USD/token circuit breakers and rolling RPM/TPM
// rate limits per virtual key and optional session.
type Breaker struct {
	cfg     config.BudgetConfig
	pricing *PricingTable
	nowFn   func() time.Time

	mu       sync.RWMutex
	keys     map[string]*atomicLedger
	sessions map[string]*atomicLedger
	limiters map[string]*SlidingWindowLimiter
}

// NewBreaker constructs a budget circuit breaker from declarative BudgetConfig.
func NewBreaker(cfg config.BudgetConfig) *Breaker {
	b := &Breaker{
		cfg:      cfg,
		pricing:  DefaultPricingTable(cfg.Pricing),
		nowFn:    time.Now,
		keys:     make(map[string]*atomicLedger),
		sessions: make(map[string]*atomicLedger),
		limiters: make(map[string]*SlidingWindowLimiter),
	}
	// Pre-register configured keys so they appear immediately in /api/budgets.
	for k := range cfg.Keys {
		b.keys[k] = &atomicLedger{}
		b.limiters[k] = NewSlidingWindowLimiter(time.Minute)
	}
	return b
}

// SetClock overrides the internal clock for deterministic sliding-window tests.
func (b *Breaker) SetClock(fn func() time.Time) {
	if fn != nil {
		b.nowFn = fn
	}
}

// Pricing exposes the active pricing table.
func (b *Breaker) Pricing() *PricingTable {
	return b.pricing
}

// Reserve performs atomic pre-flight budget and rate-limit enforcement.
// If a hard cap is reached, Reserve returns a *BudgetError without modifying balances.
func (b *Breaker) Reserve(key, session, model string, estInputTokens int64) (*Reservation, error) {
	if key == "" {
		key = "anonymous"
	}
	if estInputTokens < 0 {
		estInputTokens = 0
	}

	pol, hasPolicy := b.resolvePolicy(key)
	keyLedger, limiter := b.getOrCreateKey(key)
	var sessLedger *atomicLedger
	if session != "" {
		sessLedger = b.getOrCreateSession(key + "::" + session)
	}

	estNano := b.pricing.CostNanoUSD(model, estInputTokens, 0)
	now := b.nowFn()

	res := &Reservation{
		Key:          key,
		Session:      session,
		Model:        model,
		Policy:       pol,
		HasPolicy:    hasPolicy,
		ReservedNano: estNano,
		ReservedTok:  estInputTokens,
		keyLedger:    keyLedger,
		sessLedger:   sessLedger,
		limiter:      limiter,
	}

	if !hasPolicy {
		keyLedger.requests.Add(1)
		keyLedger.spentNano.Add(estNano)
		keyLedger.tokensUsed.Add(estInputTokens)
		if sessLedger != nil {
			sessLedger.requests.Add(1)
			sessLedger.spentNano.Add(estNano)
			sessLedger.tokensUsed.Add(estInputTokens)
		}
		return res, nil
	}

	hardStop := pol.IsHardStop()
	keyMaxNano := DollarsToNano(pol.MaxUSD)
	sessMaxNano := DollarsToNano(pol.SessionMaxUSD)

	// 1. Key USD limit (atomic CAS reservation prevents concurrent overspend).
	if keyMaxNano > 0 {
		if hardStop {
			if !tryReserveAtomic(&keyLedger.spentNano, estNano, keyMaxNano) {
				keyLedger.rejections.Add(1)
				used := NanoToDollars(keyLedger.spentNano.Load())
				rem := maxFloat(0, pol.MaxUSD-used)
				return nil, &BudgetError{
					Key:          key,
					Session:      session,
					Reason:       "key_usd_budget_exceeded",
					Message:      fmt.Sprintf("virtual key %q exceeded USD budget limit ($%.6f / $%.6f)", key, used, pol.MaxUSD),
					LimitUSD:     pol.MaxUSD,
					UsedUSD:      used,
					RemainingUSD: rem,
					TokensUsed:   keyLedger.tokensUsed.Load(),
					TokensLimit:  pol.MaxTokens,
				}
			}
		} else {
			keyLedger.spentNano.Add(estNano)
		}
	} else {
		keyLedger.spentNano.Add(estNano)
	}

	rollbackKeyUSD := func() {
		keyLedger.spentNano.Add(-estNano)
	}

	// 2. Key token limit.
	if pol.MaxTokens > 0 && hardStop {
		if !tryReserveAtomic(&keyLedger.tokensUsed, estInputTokens, pol.MaxTokens) {
			rollbackKeyUSD()
			keyLedger.rejections.Add(1)
			usedUSD := NanoToDollars(keyLedger.spentNano.Load())
			return nil, &BudgetError{
				Key:          key,
				Session:      session,
				Reason:       "key_token_budget_exceeded",
				Message:      fmt.Sprintf("virtual key %q exceeded token budget limit (%d / %d)", key, keyLedger.tokensUsed.Load(), pol.MaxTokens),
				LimitUSD:     pol.MaxUSD,
				UsedUSD:      usedUSD,
				RemainingUSD: maxFloat(0, pol.MaxUSD-usedUSD),
				TokensUsed:   keyLedger.tokensUsed.Load(),
				TokensLimit:  pol.MaxTokens,
			}
		}
	} else {
		keyLedger.tokensUsed.Add(estInputTokens)
	}

	rollbackKey := func() {
		keyLedger.spentNano.Add(-estNano)
		keyLedger.tokensUsed.Add(-estInputTokens)
	}

	// 3. Session USD & token limits (if session ID supplied).
	if sessLedger != nil {
		if sessMaxNano > 0 && hardStop {
			if !tryReserveAtomic(&sessLedger.spentNano, estNano, sessMaxNano) {
				rollbackKey()
				keyLedger.rejections.Add(1)
				sessLedger.rejections.Add(1)
				used := NanoToDollars(sessLedger.spentNano.Load())
				return nil, &BudgetError{
					Key:          key,
					Session:      session,
					Reason:       "session_usd_budget_exceeded",
					Message:      fmt.Sprintf("session %q exceeded USD budget limit ($%.6f / $%.6f)", session, used, pol.SessionMaxUSD),
					LimitUSD:     pol.SessionMaxUSD,
					UsedUSD:      used,
					RemainingUSD: maxFloat(0, pol.SessionMaxUSD-used),
					TokensUsed:   sessLedger.tokensUsed.Load(),
					TokensLimit:  pol.SessionMaxTokens,
				}
			}
		} else {
			sessLedger.spentNano.Add(estNano)
		}

		if pol.SessionMaxTokens > 0 && hardStop {
			if !tryReserveAtomic(&sessLedger.tokensUsed, estInputTokens, pol.SessionMaxTokens) {
				sessLedger.spentNano.Add(-estNano)
				rollbackKey()
				keyLedger.rejections.Add(1)
				sessLedger.rejections.Add(1)
				used := NanoToDollars(sessLedger.spentNano.Load())
				return nil, &BudgetError{
					Key:          key,
					Session:      session,
					Reason:       "session_token_budget_exceeded",
					Message:      fmt.Sprintf("session %q exceeded token budget limit (%d / %d)", session, sessLedger.tokensUsed.Load(), pol.SessionMaxTokens),
					LimitUSD:     pol.SessionMaxUSD,
					UsedUSD:      used,
					RemainingUSD: maxFloat(0, pol.SessionMaxUSD-used),
					TokensUsed:   sessLedger.tokensUsed.Load(),
					TokensLimit:  pol.SessionMaxTokens,
				}
			}
		} else {
			sessLedger.tokensUsed.Add(estInputTokens)
		}
	}

	// 4. Sliding-window RPM & TPM limits.
	if (pol.RPM > 0 || pol.TPM > 0) && hardStop {
		allowed, reason, retrySec := limiter.CheckAndConsume(now, pol.RPM, pol.TPM, estInputTokens)
		if !allowed {
			if sessLedger != nil {
				sessLedger.spentNano.Add(-estNano)
				sessLedger.tokensUsed.Add(-estInputTokens)
			}
			rollbackKey()
			keyLedger.rejections.Add(1)
			usedUSD := NanoToDollars(keyLedger.spentNano.Load())
			return nil, &BudgetError{
				Key:           key,
				Session:       session,
				Reason:        reason,
				Message:       fmt.Sprintf("virtual key %q hit rate limit (%s); retry after %ds", key, reason, retrySec),
				LimitUSD:      pol.MaxUSD,
				UsedUSD:       usedUSD,
				RemainingUSD:  maxFloat(0, pol.MaxUSD-usedUSD),
				TokensUsed:    keyLedger.tokensUsed.Load(),
				TokensLimit:   pol.MaxTokens,
				RetryAfterSec: retrySec,
			}
		}
	} else if limiter != nil {
		_, _, _ = limiter.CheckAndConsume(now, 0, 0, estInputTokens)
	}

	keyLedger.requests.Add(1)
	if sessLedger != nil {
		sessLedger.requests.Add(1)
	}
	return res, nil
}

// Reconcile adjusts a pre-flight reservation to exact post-flight token and USD usage.
// Calling Reconcile more than once is a safe no-op.
func (b *Breaker) Reconcile(res *Reservation, finalModel string, inputTokens, outputTokens int64) ReconcileResult {
	if res == nil || !res.reconciled.CompareAndSwap(false, true) {
		return ReconcileResult{}
	}
	if finalModel == "" {
		finalModel = res.Model
	}
	actualTokens := inputTokens + outputTokens
	actualNano := b.pricing.CostNanoUSD(finalModel, inputTokens, outputTokens)

	deltaNano := actualNano - res.ReservedNano
	deltaTok := actualTokens - res.ReservedTok

	newKeyNano := res.keyLedger.spentNano.Add(deltaNano)
	newKeyTok := res.keyLedger.tokensUsed.Add(deltaTok)
	if res.sessLedger != nil {
		res.sessLedger.spentNano.Add(deltaNano)
		res.sessLedger.tokensUsed.Add(deltaTok)
	}
	if res.limiter != nil && deltaTok != 0 {
		res.limiter.RecordDelta(b.nowFn(), deltaTok)
	}

	usedUSD := NanoToDollars(newKeyNano)
	result := ReconcileResult{
		CostUSD:      NanoToDollars(actualNano),
		UsedUSD:      usedUSD,
		TokensUsed:   newKeyTok,
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
	}
	if res.HasPolicy && res.Policy.MaxUSD > 0 {
		result.HasUSDLimit = true
		result.LimitUSD = res.Policy.MaxUSD
		result.RemainingUSD = maxFloat(0, res.Policy.MaxUSD-usedUSD)
	}
	return result
}

// Release refunds a reservation completely when an upstream call fails before consuming tokens.
func (b *Breaker) Release(res *Reservation) {
	b.Reconcile(res, "", 0, 0)
}

// ApplyHeaders sets standard routevcr budget & cost headers on HTTP responses.
func ApplyHeaders(h http.Header, res ReconcileResult) {
	if h == nil {
		return
	}
	h.Set("X-RouteVCR-Cost-USD", fmt.Sprintf("%.6f", res.CostUSD))
	h.Set("X-RouteVCR-Budget-Used", fmt.Sprintf("%.6f", res.UsedUSD))
	h.Set("X-RouteVCR-Tokens-Used", strconv.FormatInt(res.TokensUsed, 10))
	if res.HasUSDLimit {
		h.Set("X-RouteVCR-Budget-Limit", fmt.Sprintf("%.6f", res.LimitUSD))
		h.Set("X-RouteVCR-Budget-Remaining", fmt.Sprintf("%.6f", res.RemainingUSD))
	} else {
		h.Set("X-RouteVCR-Budget-Remaining", "unlimited")
	}
}

// ApplyRejectionHeaders writes budget headers for HTTP 429 budget circuit breaker responses.
func ApplyRejectionHeaders(h http.Header, err *BudgetError) {
	if h == nil || err == nil {
		return
	}
	h.Set("X-RouteVCR-Budget-Reason", err.Reason)
	h.Set("X-RouteVCR-Budget-Used", fmt.Sprintf("%.6f", err.UsedUSD))
	if err.LimitUSD > 0 {
		h.Set("X-RouteVCR-Budget-Limit", fmt.Sprintf("%.6f", err.LimitUSD))
		h.Set("X-RouteVCR-Budget-Remaining", fmt.Sprintf("%.6f", err.RemainingUSD))
	} else {
		h.Set("X-RouteVCR-Budget-Remaining", "0.000000")
	}
	h.Set("X-RouteVCR-Tokens-Used", strconv.FormatInt(err.TokensUsed, 10))
	if err.RetryAfterSec > 0 {
		h.Set("Retry-After", strconv.Itoa(err.RetryAfterSec))
	}
}

// Snapshots returns sorted budget snapshots for all tracked virtual keys.
func (b *Breaker) Snapshots() []KeyBudgetSnapshot {
	b.mu.RLock()
	keys := make([]string, 0, len(b.keys))
	for k := range b.keys {
		keys = append(keys, k)
	}
	b.mu.RUnlock()
	sort.Strings(keys)

	now := b.nowFn()
	out := make([]KeyBudgetSnapshot, 0, len(keys))
	for _, k := range keys {
		b.mu.RLock()
		ledger := b.keys[k]
		lim := b.limiters[k]
		b.mu.RUnlock()

		pol, hasPol := b.resolvePolicy(k)
		usedUSD := NanoToDollars(ledger.spentNano.Load())
		tokUsed := ledger.tokensUsed.Load()
		curRPM, curTPM := 0, int64(0)
		if lim != nil {
			curRPM, curTPM = lim.Counts(now)
		}

		snap := KeyBudgetSnapshot{
			Key:         k,
			UsedUSD:     usedUSD,
			TokensUsed:  tokUsed,
			Requests:    ledger.requests.Load(),
			Rejections:  ledger.rejections.Load(),
			CurrentRPM:  curRPM,
			CurrentTPM:  curTPM,
		}
		if hasPol {
			snap.LimitUSD = pol.MaxUSD
			snap.HasUSDLimit = pol.MaxUSD > 0
			if pol.MaxUSD > 0 {
				snap.RemainingUSD = maxFloat(0, pol.MaxUSD-usedUSD)
				if usedUSD >= pol.MaxUSD {
					snap.Tripped = true
				}
			}
			snap.TokensLimit = pol.MaxTokens
			if pol.MaxTokens > 0 && tokUsed >= pol.MaxTokens {
				snap.Tripped = true
			}
			snap.LimitRPM = pol.RPM
			snap.LimitTPM = pol.TPM
		}
		out = append(out, snap)
	}
	return out
}

func (b *Breaker) resolvePolicy(key string) (config.KeyBudgetPolicy, bool) {
	if pol, ok := b.cfg.Keys[key]; ok {
		return pol, true
	}
	if b.cfg.Default != nil {
		return *b.cfg.Default, true
	}
	return config.KeyBudgetPolicy{}, false
}

func (b *Breaker) getOrCreateKey(key string) (*atomicLedger, *SlidingWindowLimiter) {
	b.mu.RLock()
	l, ok := b.keys[key]
	lim := b.limiters[key]
	b.mu.RUnlock()
	if ok {
		return l, lim
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if l, ok = b.keys[key]; ok {
		return l, b.limiters[key]
	}
	l = &atomicLedger{}
	lim = NewSlidingWindowLimiter(time.Minute)
	b.keys[key] = l
	b.limiters[key] = lim
	return l, lim
}

func (b *Breaker) getOrCreateSession(sessKey string) *atomicLedger {
	b.mu.RLock()
	l, ok := b.sessions[sessKey]
	b.mu.RUnlock()
	if ok {
		return l
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if l, ok = b.sessions[sessKey]; ok {
		return l
	}
	l = &atomicLedger{}
	b.sessions[sessKey] = l
	return l
}

// tryReserveAtomic atomically reserves delta only if current < limit and current+delta <= limit.
func tryReserveAtomic(counter *atomic.Int64, delta, limit int64) bool {
	for {
		cur := counter.Load()
		if cur >= limit {
			return false
		}
		if cur+delta > limit {
			return false
		}
		if counter.CompareAndSwap(cur, cur+delta) {
			return true
		}
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
