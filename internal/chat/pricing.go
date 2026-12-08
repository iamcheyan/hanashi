package chat

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// USD per million tokens. Pointer rates distinguish unknown prices from free usage.
type PriceRates struct {
	Input        float64
	Output       float64
	CacheRead    *float64
	CacheWrite   *float64
	CacheWrite1h *float64
}

type PriceTier struct {
	Above int
	PriceRates
}

type ModelPrice struct {
	PriceRates
	Tiers   []PriceTier
	Context int
	Source  string
}

//go:embed bedrock-prices.json
var bedrockPriceData []byte

var bedrockPrices = func() map[string]ModelPrice {
	var prices map[string]ModelPrice
	if err := json.Unmarshal(bedrockPriceData, &prices); err != nil {
		panic(err)
	}
	return prices
}()

// Exact profile IDs have their own prices. Opaque custom profiles and ARNs require overrides.
func BedrockPrice(model string) (ModelPrice, bool) {
	p, ok := bedrockPrices[model]
	return p, ok
}

// EstimateCost mirrors Pi's separate usage buckets and highest matching context tier.
// Bedrock inputTokens already excludes cache reads and writes.
func EstimateCost(p ModelPrice, u *Usage) (float64, bool) {
	if u == nil {
		return 0, false
	}
	rates := p.PriceRates
	prompt := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
	threshold := -1
	for _, tier := range p.Tiers {
		if prompt > tier.Above && tier.Above > threshold {
			rates, threshold = tier.PriceRates, tier.Above
		}
	}
	longWrite := u.CacheWrite1hTokens
	shortWrite := u.CacheWriteTokens - longWrite
	longRate := rates.CacheWrite1h
	if longRate == nil && strings.HasPrefix(p.Source, "models.dev") {
		// Pi's Anthropic one-hour write price is twice the selected input rate.
		v := rates.Input * 2
		longRate = &v
	}
	total := float64(u.InputTokens)*rates.Input + float64(u.OutputTokens)*rates.Output
	for _, bucket := range []struct {
		tokens int
		rate   *float64
	}{
		{u.CacheReadTokens, rates.CacheRead}, {shortWrite, rates.CacheWrite}, {longWrite, longRate},
	} {
		if bucket.tokens > 0 {
			if bucket.rate == nil {
				return 0, false
			}
			total += float64(bucket.tokens) * *bucket.rate
		}
	}
	return total / 1e6, true
}
