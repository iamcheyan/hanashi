package terminal

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func loadBrowserPolicy(t *testing.T) *BrowserPolicy {
	t.Helper()
	data, err := os.ReadFile("../../plugins/vim-browser/browser.json")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ParseBrowserPolicy(data)
	if err != nil {
		t.Fatal(err)
	}
	return &policy
}

func TestTranscriptNavigation(t *testing.T) {
	v := transcriptView{rows: strings.Split("中文abc\nx\n123456\nfinal", "\n"), policy: *loadBrowserPolicy(t)}
	for _, tt := range []struct {
		key      key
		text     string
		row, col int
	}{
		{keyText, "l", 0, 2}, {keyRight, "", 0, 4}, {keyDown, "", 1, 0},
		{keyDown, "", 2, 4}, {2, "", 2, 4}, {6, "", 2, 4}, {keyText, "k", 1, 0}, {keyText, "j", 2, 4}, {keyText, "G", 3, 4},
		{keyText, "K", 1, 0}, {keyPageUp, "", 0, 4}, {keyText, "g", 0, 4}, {keyLeft, "", 0, 2},
	} {
		if !v.move(tt.key, tt.text, 2) || v.row != tt.row || v.column != tt.col {
			t.Fatalf("%v %q moved to (%d,%d), want (%d,%d)", tt.key, tt.text, v.row, v.column, tt.row, tt.col)
		}
	}
	if v.top != -4 {
		t.Fatalf("page keys should scroll the viewport, got top %d", v.top)
	}
	if !v.move(keyText, "J", 2) || v.row != 2 {
		t.Fatal("J should page down while j moves one row")
	}
	if v.move(keyText, "e", 2) {
		t.Fatal("e should return from transcript browsing")
	}
	if v.move(keyText, "A", 2) {
		t.Fatal("A should return to input")
	}
}

func TestParseBrowserPolicy(t *testing.T) {
	for _, data := range []string{
		`{`, `null`, `{}`, `{"bindings":{}}`,
		`{"bindings":{"jj":"down"}}`,
		`{"bindings":{"":"down"}}`,
		`{"bindings":{"j":"execute"}}`,
	} {
		if _, err := ParseBrowserPolicy([]byte(data)); err == nil {
			t.Errorf("accepted invalid policy %s", data)
		}
	}
	policy, err := ParseBrowserPolicy([]byte(`{"bindings":{"下":"down","x":"export"}}`))
	if err != nil || policy.Bindings["下"] != "down" || policy.Bindings["x"] != "export" {
		t.Fatalf("custom policy = %#v, %v", policy, err)
	}
}

func TestTranscriptDefaultKeysWithoutVimBindings(t *testing.T) {
	v := transcriptView{rows: []string{"中文abc", "short", "last"}}
	for _, text := range []string{"j", "k", "q", "e", "G", "$"} {
		if !v.move(keyText, text, 1) || v.row != 0 || v.column != 0 {
			t.Fatalf("unconfigured binding %q changed the view", text)
		}
	}
	for _, tt := range []struct {
		key      key
		row, col int
	}{
		{keyRight, 0, 2}, {keyEnd, 0, 6}, {keyHome, 0, 0},
		{keyDown, 1, 0}, {keyPageDown, 2, 0}, {keyPageUp, 1, 0},
		{keyUp, 0, 0},
	} {
		if !v.move(tt.key, "", 1) || v.row != tt.row || v.column != tt.col {
			t.Fatalf("key %v moved to (%d,%d), want (%d,%d)", tt.key, v.row, v.column, tt.row, tt.col)
		}
	}
	v.preferred = 3
	v.move(keyIgnore, "", 1)
	if v.column != 2 {
		t.Fatalf("resize normalization split a wide character: %d", v.column)
	}
	for _, k := range []key{0x1b, 3} {
		if v.move(k, "", 1) {
			t.Fatalf("key %v should leave the browser", k)
		}
	}
}

func TestTranscriptRequiresPolicy(t *testing.T) {
	ed, out := withKeys(t, "q")
	ed.VimMode = true
	ed.Transcript = func(int) string { return "conversation" }
	if err := ed.BrowseTranscript(ed.Transcript); err == nil {
		t.Fatal("public browser entry accepted a nil policy")
	}
	if err := ed.browseTranscript(-1); err == nil {
		t.Fatal("internal browser entry accepted a nil policy")
	}
	if out.Len() != 0 {
		t.Fatalf("disabled browser wrote terminal escapes: %q", out.String())
	}
}

func TestTranscriptExportUsesPolicy(t *testing.T) {
	for _, fail := range []bool{false, true} {
		ed, out := withKeys(t, "exq")
		ed.BrowserPolicy = &BrowserPolicy{Bindings: map[string]string{"x": "export", "q": "quit"}}
		ed.Transcript = func(int) string { return "conversation" }
		calls := 0
		failure := errors.New("export failed")
		ed.TranscriptExport = func() (string, error) {
			calls++
			if fail {
				return "", failure
			}
			return "session.md", nil
		}
		err := ed.browseTranscript(-1)
		if calls != 1 || (fail && !errors.Is(err, failure)) || (!fail && err != nil) {
			t.Fatalf("export calls = %d, error = %v", calls, err)
		}
		if !fail && !strings.Contains(out.String(), "Exported session to session.md") {
			t.Fatalf("missing export confirmation: %q", out.String())
		}
		if !strings.HasSuffix(out.String(), "\x1b[?1049l\x1b[?25h") {
			t.Fatal("export did not restore terminal screen and cursor")
		}
	}
}

func TestTranscriptFocusUsesFullWidthBackgroundInsteadOfReverseVideo(t *testing.T) {
	row := highlightTranscriptRow("\x1b[31mhello\x1b[0m", 12)
	if strings.Contains(row, "\x1b[7m") || !strings.Contains(row, transcriptHighlight) || ansi.StringWidth(row) != 12 || !strings.Contains(row, "\x1b[0m"+transcriptHighlight) {
		t.Fatalf("expected full-width background highlight: %q width=%d", row, ansi.StringWidth(row))
	}
}

func TestTranscriptPreservesStylesAndFooter(t *testing.T) {
	const styled = "\x1b[38;5;221m中文标题\x1b[0m"
	rows := transcriptRows(styled, 4)
	if len(rows) != 2 || rows[1] != "\x1b[38;5;221m标题\x1b[0m" {
		t.Fatalf("wrapped title lost styling: %q", rows)
	}
	ed, out := withKeys(t, "Kq")
	ed.Color = true
	ed.BrowserPolicy = loadBrowserPolicy(t)
	ed.Transcript = func(int) string { return styled + "\n" + strings.Repeat("history\n", 30) }
	ed.TranscriptHelp = func() string { return "Arrows/jk move · JK page · e export" }
	ed.SetBottom(func(int) []string { return []string{"Model and usage"} })
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	frame := out.String()
	if !strings.Contains(frame, styled) || strings.Count(frame, "\x1b[24;1HModel and usage") != 2 || !strings.Contains(frame, transcriptHighlight) || strings.Contains(frame, "\x1b[7m") ||
		!strings.Contains(frame, "\x1b[23;1H\x1b[1;35m✦ \x1b[0;36mArrows/jk move · JK page · e export") || strings.Contains(frame, " q") ||
		!strings.HasPrefix(frame, "\x1b[?25l\x1b[?1049h\x1b[?25l") ||
		strings.Count(frame, "\x1b[?25l\x1b[H\x1b[2J") != 2 ||
		strings.Count(frame, "Model and usage\x1b[?25l") != 2 ||
		strings.Count(frame, "\x1b[?25h") != 1 ||
		!strings.HasSuffix(frame, "\x1b[?1049l\x1b[?25h") {
		t.Fatalf("unexpected browser frames: %q", frame)
	}
}
