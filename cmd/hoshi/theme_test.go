package main

import (
	"strings"
	"testing"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/terminal"
	"github.com/iamcheyan/hoshi/internal/theme"
)

func withTheme(t *testing.T, name string) {
	t.Helper()
	if !theme.Set(name) {
		t.Fatalf("unknown theme %q", name)
	}
	t.Cleanup(func() { theme.Set("default") })
}

func TestThemeSwitchRepaintsToolDiffAndFooter(t *testing.T) {
	toolLine := func() string {
		return formatToolResultStyled(chat.ToolCall{Name: "shell"}, time.Millisecond, chat.ToolOutput{Text: "ok"}, nil, true)
	}
	withTheme(t, "default")
	def := toolLine()
	withTheme(t, "blue")
	blue := theme.Blue()
	if got := toolLine(); got == def || !strings.Contains(got, "\x1b["+blue.Tool+"m") {
		t.Fatalf("tool line ignored the active theme:\ndefault=%q\nblue=%q", def, got)
	}
	if diff := styleFileDiff("+added\n-removed", true); !strings.Contains(diff, blue.DiffAdded) || !strings.Contains(diff, blue.DiffRemoved) {
		t.Fatalf("diff ignored the active theme: %q", diff)
	}
	if bar := terminal.RenderStatusBar(terminal.Footer{Model: "m", Color: true}, 20); !strings.Contains(bar, blue.FooterBG) {
		t.Fatalf("status bar ignored the theme background: %q", bar)
	}
}

func TestThemeLabelsCoverEveryTheme(t *testing.T) {
	a := app{lang: "en"}
	for _, name := range theme.Names() {
		if label := a.themeLabel(name); label == "" {
			t.Fatalf("theme %q has no label", name)
		}
	}
}
