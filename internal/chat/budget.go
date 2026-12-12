package chat

import (
	"math"
	"math/bits"

	"golang.org/x/text/width"
)

// EstimateInput is informational. It includes the active transcript and does
// not modify the request or determine whether it can be sent.
func EstimateInput(req Request) int {
	total := uint64(11) + textTokens(req.Text)
	if req.System != "" {
		total += 8 + textTokens(req.System)
	}
	for _, img := range req.Images {
		if img.Width <= 0 || img.Height <= 0 {
			continue
		}
		hi, lo := bits.Mul64(uint64(img.Width), uint64(img.Height))
		if hi >= 750 {
			return math.MaxInt
		}
		cost, rest := bits.Div64(hi, lo, 750)
		if cost >= math.MaxInt-total {
			return math.MaxInt
		}
		total += cost
		if rest != 0 {
			total++
		}
	}
	for _, message := range req.Context {
		size := uint64(8) + textTokens(message.Summary) + textTokens(message.Output)
		for _, block := range message.ContentBlocks() {
			size += textTokens(block.Text) + textTokens(block.Thinking) + textTokens(string(block.Arguments))
		}
		for _, section := range message.Sections {
			if section.Text != nil {
				size += textTokens(*section.Text)
			}
		}
		if size >= math.MaxInt-total {
			return math.MaxInt
		}
		total += size
	}
	for _, turn := range req.History {
		cost := 16 + textTokens(turn.User) + textTokens(turn.Assistant)
		if cost >= math.MaxInt-total {
			return math.MaxInt
		}
		total += cost
	}
	return int(total)
}

func textTokens(text string) uint64 {
	var ascii, tokens uint64
	for _, r := range text {
		if r < 128 {
			ascii++
			continue
		}
		tokens++
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			tokens++
		}
	}
	return tokens + (ascii+2)/3
}
