package chat

import (
	"math"
	"testing"
)

func TestBedrockPricingBucketsAndBoundary(t *testing.T) {
	read, write := 0.5, 3.75
	base := PriceRates{Input: 3, Output: 15, CacheRead: &read, CacheWrite: &write}
	tier := base
	tier.Input = 6
	tier.Output = 30
	p := ModelPrice{PriceRates: base, Tiers: []PriceTier{{Above: 100, PriceRates: tier}}, Source: "models.dev"}
	u := Usage{InputTokens: 70, OutputTokens: 2, CacheReadTokens: 20, CacheWriteTokens: 10, CacheWrite1hTokens: 3}
	for _, tc := range []struct {
		in   int
		want float64
	}{{70, 70*3 + 2*15 + 20*0.5 + 7*3.75 + 3*6}, {71, 71*6 + 2*30 + 20*0.5 + 7*3.75 + 3*12}} {
		u.InputTokens = tc.in
		cost, ok := EstimateCost(p, &u)
		if !ok || math.Abs(cost-tc.want/1e6) > 1e-12 {
			t.Fatalf("input=%d cost=%v", tc.in, cost)
		}
	}
	p.Source = "config"
	if _, ok := EstimateCost(p, &u); ok {
		t.Fatal("missing custom one-hour rate")
	}
	if _, ok := BedrockPrice("us.amazon.nova-lite-v1:0"); !ok {
		t.Fatal("missing regional model price")
	}
	if _, ok := BedrockPrice("opaque-profile"); ok {
		t.Fatal("unexpected price for unknown profile")
	}
}
