package chat

import (
	"math"
	"strings"
	"testing"
)

func TestEstimateIncludesAllTurns(t *testing.T) {
	req := Request{Model: "qwen2.5:1.5b", Text: " abc日本éＡ ", System: "rules",
		Images:  []Image{{Width: 751, Height: 1}},
		History: []Pair{{"a", "b"}, {strings.Repeat("x", 90), "too big"}, {"new", "yes"}}}
	if estimate := EstimateInput(req); estimate != 117 || len(req.History) != 3 {
		t.Fatalf("estimate=%d history=%d", estimate, len(req.History))
	}
}

func TestValidateSendRejectsInvalidInput(t *testing.T) {
	for name, mutate := range map[string]func(*Request){
		"model":            func(r *Request) { r.Model = "bad model" },
		"managed prompt":   func(r *Request) { r.Model = "arn:aws:bedrock:us-east-1:123:prompt/example" },
		"output":           func(r *Request) { r.MaxOutput = -1 },
		"empty":            func(r *Request) { r.Text = " \n　" },
		"image format":     func(r *Request) { r.Images = []Image{{Data: []byte{1}, Format: "svg", Width: 1, Height: 1}} },
		"image dimensions": func(r *Request) { r.Images = []Image{{Data: []byte{1}, Format: "png", Width: 0, Height: 1}} },
		"no bytes":         func(r *Request) { r.Images = []Image{{Format: "png", Width: 1, Height: 1}} },
		"history":          func(r *Request) { r.History = []Pair{{User: "missing reply"}} },
	} {
		t.Run(name, func(t *testing.T) {
			r := Request{Model: "model", Text: "abc", MaxOutput: 1}
			mutate(&r)
			if err := validateSend(r); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
}

func TestEstimateImageCostSaturates(t *testing.T) {
	r := Request{Images: []Image{{Width: 750, Height: 1}}}
	if estimate := EstimateInput(r); estimate != 12 {
		t.Fatalf("estimate=%d", estimate)
	}
	r.Images[0].Width, r.Images[0].Height = math.MaxInt, math.MaxInt
	if estimate := EstimateInput(r); estimate != math.MaxInt {
		t.Fatalf("estimate=%d", estimate)
	}
}
