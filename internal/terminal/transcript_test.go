package terminal

import (
	"strings"
	"testing"
)

func TestTranscriptNavigation(t *testing.T) {
	v := transcriptView{rows: strings.Split("中文abc\nx\n123456\nfinal", "\n")}
	for _, tt := range []struct {
		key      key
		text     string
		row, col int
	}{
		{keyText, "l", 0, 2}, {keyRight, "", 0, 4}, {keyDown, "", 1, 0},
		{keyDown, "", 2, 4}, {2, "", 2, 4}, {6, "", 2, 4}, {keyText, "k", 0, 4}, {keyText, "j", 2, 4}, {keyText, "G", 3, 4},
		{keyPageUp, "", 1, 0}, {keyText, "g", 0, 4}, {keyLeft, "", 0, 2},
	} {
		if !v.move(tt.key, tt.text, 2) || v.row != tt.row || v.column != tt.col {
			t.Fatalf("%v %q moved to (%d,%d), want (%d,%d)", tt.key, tt.text, v.row, v.column, tt.row, tt.col)
		}
	}
	if v.top != -2 {
		t.Fatalf("page keys should scroll the viewport, got top %d", v.top)
	}
	if v.move(keyText, "A", 2) {
		t.Fatal("A should return to input")
	}
}

func TestTranscriptPreservesStylesAndFooter(t *testing.T) {
	const styled = "\x1b[38;5;221m中文标题\x1b[0m"
	rows := transcriptRows(styled, 4)
	if len(rows) != 2 || rows[1] != "\x1b[38;5;221m标题\x1b[0m" {
		t.Fatalf("wrapped title lost styling: %q", rows)
	}
	ed, out := withKeys(t, "kq")
	ed.Color = true
	ed.Transcript = func(int) string { return styled + "\n" + strings.Repeat("history\n", 30) }
	ed.TranscriptHelp = func() string { return "Browser controls" }
	ed.SetBottom(func(int) []string { return []string{"Model and usage"} })
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	frame := out.String()
	if !strings.Contains(frame, styled) || strings.Count(frame, "\x1b[24;1HModel and usage") != 2 ||
		!strings.Contains(frame, "\x1b[23;1H\x1b[1;35m✦ \x1b[0;36mBrowser controls") || strings.Contains(frame, " q") ||
		!strings.HasPrefix(frame, "\x1b[?25l\x1b[?1049h\x1b[?25l") ||
		strings.Count(frame, "\x1b[?25l\x1b[H\x1b[2J") != 2 ||
		strings.Count(frame, "Model and usage\x1b[?25l") != 2 ||
		strings.Count(frame, "\x1b[?25h") != 1 ||
		!strings.HasSuffix(frame, "\x1b[?1049l\x1b[?25h") {
		t.Fatalf("unexpected browser frames: %q", frame)
	}
}
