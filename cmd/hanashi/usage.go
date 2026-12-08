package main

import "github.com/iamcheyan/hoshi/internal/chat"

func (a *app) modelPrice(model string) (chat.ModelPrice, bool) {
	m := a.cfg.ModelInfo(model)
	if m.InputPerMillion != nil && m.OutputPerMillion != nil {
		return chat.ModelPrice{Source: "config", PriceRates: chat.PriceRates{Input: *m.InputPerMillion, Output: *m.OutputPerMillion, CacheRead: m.CacheReadPerMillion, CacheWrite: m.CacheWritePerMillion, CacheWrite1h: m.CacheWrite1hPerMillion}}, true
	}
	if a.cfg.Provider == "bedrock" {
		return chat.BedrockPrice(model)
	}
	return chat.ModelPrice{}, false
}
func (a *app) cost(model string, u *chat.Usage) (float64, bool) {
	p, ok := a.modelPrice(model)
	if !ok {
		return 0, false
	}
	return chat.EstimateCost(p, u)
}

func (a *app) sessionUsage() (usage chat.Usage, total float64, unknown, unpriced int) {
	for _, t := range a.session.Turns {
		u := t.Usage
		if u == nil {
			unknown++
			unpriced++
			continue
		}
		usage.InputTokens += u.InputTokens
		usage.OutputTokens += u.OutputTokens
		usage.TotalTokens += u.TotalTokens
		usage.CacheReadTokens += u.CacheReadTokens
		usage.CacheWriteTokens += u.CacheWriteTokens
		usage.CacheWrite1hTokens += u.CacheWrite1hTokens
		if t.EstimatedCost != nil {
			total += *t.EstimatedCost
		} else {
			unpriced++
		}
	}
	return
}
