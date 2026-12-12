package terminal

import (
	"strings"
	"testing"
)

func TestFormatTokensMatchesPi(t *testing.T) {
	cases := []struct {
		n    int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1.0k"},
		{1500, "1.5k"},
		{9999, "10.0k"},
		{10000, "10k"},
		{10500, "11k"},
		{272000, "272k"},
		{14000, "14k"},
		{1400, "1.4k"},
		{999999, "1000k"},
		{1_000_000, "1.0M"},
		{4_000_000, "4.0M"},
		{10_000_000, "10M"},
	}
	for _, tc := range cases {
		if got := FormatTokens(tc.n); got != tc.want {
			t.Errorf("FormatTokens(%d)=%q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestFooterPinsStatsLeftAndModelRight(t *testing.T) {
	hit := 10.3
	cost := 0.076
	percent := 9.7
	lines := RenderFooter(Footer{
		Path:           "/private/tmp/pi",
		Provider:       "openai-codex",
		Model:          "gpt-5.6-sol",
		Thinking:       "high",
		Input:          14000,
		Output:         206,
		CacheRead:      1400,
		CacheHit:       &hit,
		Cost:           &cost,
		ContextPercent: &percent,
		ContextWindow:  272000,
		Auto:           true,
		Color:          false,
	}, 96)
	if len(lines) != 2 || lines[0] != "/private/tmp/pi" {
		t.Fatalf("path line: %#v", lines)
	}
	left := "↑14k ↓206 R1.4k CH10.3% $0.076 9.7%/272k (auto)"
	right := "(openai-codex) gpt-5.6-sol • high"
	if !strings.HasPrefix(lines[1], left) || !strings.HasSuffix(lines[1], right) {
		t.Fatalf("stats line:\n%q", lines[1])
	}
	if strings.TrimSpace(lines[1][len(left):len(lines[1])-len(right)]) != "" {
		t.Fatalf("model is not right aligned: %q", lines[1])
	}
	if got := len([]rune(lines[1])); got != 96 {
		t.Fatalf("width %d, want 96: %q", got, lines[1])
	}
}

func TestFooterDimsAndWarnsOnContext(t *testing.T) {
	percent := 91.0
	lines := RenderFooter(Footer{
		Path: "~/src", Model: "m", ContextPercent: &percent, ContextWindow: 1000, Color: true,
	}, 40)
	if !strings.Contains(lines[1], "\x1b[31m91.0%/1.0k\x1b[39m") || !strings.Contains(lines[1], "\x1b[90m") {
		t.Fatalf("missing colors: %q", lines[1])
	}
	narrow := RenderFooter(Footer{Path: "somewhere", Model: "a-very-long-model-name", Thinking: "high"}, 24)
	if len([]rune(narrow[0])) > 24 || len([]rune(narrow[1])) > 24 {
		t.Fatalf("overflow: %#v", narrow)
	}
}

func TestRenderHeaderAlignsTitleLeftAndWorkspaceRight(t *testing.T) {
	line := RenderHeader("✦ hoshi", "~/development/hoshi (main) • 未命名", 60, false)
	if !strings.HasPrefix(line, "✦ hoshi") || !strings.HasSuffix(line, "~/development/hoshi (main) • 未命名") {
		t.Fatalf("header = %q", line)
	}
	if got := visibleWidth(line); got != 60 {
		t.Fatalf("visibleWidth = %d, want 60: %q", got, line)
	}
}

func TestChatOnlyStatusBarKeepsUsageWithoutThinkingBadge(t *testing.T) {
	got := RenderStatusBar(Footer{Model: "qwen3:4b", Thinking: "off", ToolsOff: true, Style: "chat-only", Input: 200, ContextWindow: 8192, Color: true}, 120)
	if !strings.Contains(got, "↑200") || !strings.Contains(got, "qwen3:4b") || strings.Contains(got, "thinking") || strings.Contains(got, "brief") || !strings.Contains(got, "\x1b[90m") {
		t.Fatalf("unexpected chat-only status bar: %q", got)
	}
}

func TestRenderStatusBarUsesDynamicRightStatusInsteadOfModel(t *testing.T) {
	got := RenderStatusBar(Footer{Model: "model-name", Provider: "provider", Thinking: "high", StatusRight: "↑ 浏览历史 · 下方还有 42 行", ContextWindow: 32000, Color: false}, 96)
	if !strings.Contains(got, "↑ 浏览历史 · 下方还有 42 行") || strings.Contains(got, "model-name") || strings.Contains(got, "provider") || strings.Contains(got, "thinking") {
		t.Fatalf("dynamic status did not replace model slot: %q", got)
	}
}

func TestRenderStatusBarShowsStyleBadge(t *testing.T) {
	bar := RenderStatusBar(Footer{
		Provider:      "openai",
		Model:         "qwen3:4b",
		Thinking:      "off",
		ContextWindow: 32000,
		Style:         "brief",
	}, 96)
	if strings.Contains(bar, "eco") || !strings.Contains(bar, "• brief") {
		t.Fatalf("expected brief badge without Eco: %q", bar)
	}
}
