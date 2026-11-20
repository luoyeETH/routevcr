package budget

import (
	"math"
	"strings"

	"github.com/luoyeETH/routevcr/internal/config"
)

// NanoUSDPerDollar represents $1.00 in integer nanodollars for exact atomic accounting.
const NanoUSDPerDollar int64 = 1_000_000_000

// ModelPrice defines USD pricing per 1,000,000 tokens.
type ModelPrice struct {
	InputPer1M  float64 `json:"input_per_1m"`
	OutputPer1M float64 `json:"output_per_1m"`
}

// PricingTable resolves model names to USD per-million-token pricing.
type PricingTable struct {
	prices   map[string]ModelPrice
	fallback ModelPrice
}

// DefaultPricingTable constructs a pricing table seeded with standard OpenAI
// and Anthropic model rates, plus optional user overrides.
func DefaultPricingTable(overrides map[string]config.ModelPriceConfig) *PricingTable {
	base := map[string]ModelPrice{
		// OpenAI family
		"gpt-4o":            {InputPer1M: 2.50, OutputPer1M: 10.00},
		"gpt-4o-mini":       {InputPer1M: 0.15, OutputPer1M: 0.60},
		"gpt-4.1":           {InputPer1M: 2.00, OutputPer1M: 8.00},
		"gpt-4.1-mini":      {InputPer1M: 0.40, OutputPer1M: 1.60},
		"gpt-4.1-nano":      {InputPer1M: 0.10, OutputPer1M: 0.40},
		"o3-mini":           {InputPer1M: 1.10, OutputPer1M: 4.40},
		"o4-mini":           {InputPer1M: 1.10, OutputPer1M: 4.40},
		// Anthropic family
		"claude-sonnet-4":            {InputPer1M: 3.00, OutputPer1M: 15.00},
		"claude-sonnet-4-20250514":   {InputPer1M: 3.00, OutputPer1M: 15.00},
		"claude-3-7-sonnet":          {InputPer1M: 3.00, OutputPer1M: 15.00},
		"claude-3-5-sonnet":          {InputPer1M: 3.00, OutputPer1M: 15.00},
		"claude-3-5-sonnet-20241022": {InputPer1M: 3.00, OutputPer1M: 15.00},
		"claude-3-5-haiku":           {InputPer1M: 0.80, OutputPer1M: 4.00},
		"claude-3-5-haiku-20241022":  {InputPer1M: 0.80, OutputPer1M: 4.00},
		"claude-opus-4":              {InputPer1M: 15.00, OutputPer1M: 75.00},
	}
	for k, v := range overrides {
		base[strings.ToLower(strings.TrimSpace(k))] = ModelPrice{
			InputPer1M:  v.InputPer1M,
			OutputPer1M: v.OutputPer1M,
		}
	}
	return &PricingTable{
		prices:   base,
		fallback: ModelPrice{InputPer1M: 1.00, OutputPer1M: 3.00},
	}
}

// Lookup returns the best-matching ModelPrice via exact match, longest prefix match, or fallback.
func (pt *PricingTable) Lookup(model string) ModelPrice {
	norm := strings.ToLower(strings.TrimSpace(model))
	if p, ok := pt.prices[norm]; ok {
		return p
	}
	bestLen := 0
	var best ModelPrice
	for prefix, p := range pt.prices {
		if strings.HasPrefix(norm, prefix) && len(prefix) > bestLen {
			bestLen = len(prefix)
			best = p
		}
	}
	if bestLen > 0 {
		return best
	}
	return pt.fallback
}

// CostNanoUSD calculates token cost in integer nanodollars.
func (pt *PricingTable) CostNanoUSD(model string, inputTokens, outputTokens int64) int64 {
	if inputTokens < 0 {
		inputTokens = 0
	}
	if outputTokens < 0 {
		outputTokens = 0
	}
	price := pt.Lookup(model)
	usd := (float64(inputTokens)/1_000_000.0)*price.InputPer1M +
		(float64(outputTokens)/1_000_000.0)*price.OutputPer1M
	return DollarsToNano(usd)
}

// DollarsToNano converts USD float64 into integer nanodollars.
func DollarsToNano(usd float64) int64 {
	if usd <= 0 {
		return 0
	}
	return int64(math.Round(usd * float64(NanoUSDPerDollar)))
}

// NanoToDollars converts integer nanodollars into USD float64.
func NanoToDollars(nano int64) float64 {
	return float64(nano) / float64(NanoUSDPerDollar)
}
