package terminal

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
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

func TestBusyBrowserEscBrowsesAndCtrlCInterrupts(t *testing.T) {
	policy := &BrowserPolicy{Bindings: map[string]string{"v": "browse"}}
	if got := busyBrowserAction(policy, 3, ""); got != "interrupt" {
		t.Fatalf("Ctrl+C action=%q", got)
	}
	// Esc is the Vim-mode key: while the model runs it opens the reader
	// instead of interrupting generation.
	if got := busyBrowserAction(policy, 0x1b, ""); got != "browse" {
		t.Fatalf("Esc action=%q", got)
	}
	// "v" without an explicit binding should not browse; only Esc (and
	// explicit policy bindings) open the reader.
	if got := busyBrowserAction(&BrowserPolicy{Bindings: map[string]string{}}, keyText, "v"); got != "" {
		t.Fatalf("bare v without binding action=%q", got)
	}
	if got := busyBrowserAction(policy, keyText, "v"); got != "browse" {
		t.Fatalf("browse key action=%q", got)
	}
	if got := busyBrowserAction(policy, keyText, "x"); got != "" {
		t.Fatalf("unbound key action=%q", got)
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
	policy, err := ParseBrowserPolicy([]byte(`{"bindings":{"下":"down","x":"export","v":"browse"}}`))
	if err != nil || policy.Bindings["下"] != "down" || policy.Bindings["x"] != "export" || policy.Bindings["v"] != "browse" {
		t.Fatalf("custom policy = %#v, %v", policy, err)
	}
}

func TestDefaultBrowserPolicyUsesJKEscAndA(t *testing.T) {
	p := DefaultBrowserPolicy()
	v := transcriptView{rows: []string{"first", "middle", "last"}, row: 1, policy: p}
	if !v.move(keyText, "j", 1) || v.row != 2 {
		t.Fatalf("j should move down, row=%d", v.row)
	}
	if !v.move(keyText, "k", 1) || v.row != 1 {
		t.Fatalf("k should move up, row=%d", v.row)
	}
	if v.move(0x1b, "", 1) {
		t.Fatal("Esc should leave browser mode")
	}
	if v.move(keyText, "a", 1) {
		t.Fatal("a should leave browser mode")
	}
}

func TestReaderReturnsToInputWithInsertKeys(t *testing.T) {
	for name, policy := range map[string]*BrowserPolicy{"built-in": func() *BrowserPolicy { p := DefaultBrowserPolicy(); return &p }(), "plugin": loadBrowserPolicy(t)} {
		for _, input := range []struct {
			name string
			key  key
			text string
		}{
			{"Esc", 0x1b, ""}, {"Enter", '\r', ""}, {"LF", '\n', ""}, {"modified Enter", keyNewline, ""},
			{"i", keyText, "i"}, {"I", keyText, "I"}, {"a", keyText, "a"}, {"A", keyText, "A"}, {"o", keyText, "o"}, {"O", keyText, "O"},
		} {
			t.Run(name+"/"+input.name, func(t *testing.T) {
				v := transcriptView{rows: []string{"first", "second"}, row: 1, top: 1, policy: *policy}
				if v.move(input.key, input.text, 1) || v.top != 1 {
					t.Fatalf("key did not return while retaining viewport: %+v", v)
				}
			})
		}
	}
}

func TestTranscriptMouseWheelScrollsViewportWithoutMovingSelection(t *testing.T) {
	v := transcriptView{rows: []string{"0", "1", "2", "3", "4", "5", "6", "7"}, row: 6, top: 4, visual: true, visualStart: 5}
	v.scrollViewport(-3, 4)
	if v.top != 1 || v.row != 6 || v.visualStart != 5 || !v.viewportDetached {
		t.Fatalf("wheel up changed cursor or selection: %+v", v)
	}
	v.scrollViewport(3, 4)
	if v.top != 4 || v.row != 6 || v.visualStart != 5 {
		t.Fatalf("wheel down changed cursor or selection: %+v", v)
	}
	v.scrollViewport(-100, 4)
	if v.top != 0 {
		t.Fatalf("top not clamped: %d", v.top)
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
		if !strings.HasSuffix(out.String(), "\x1b[?1049l\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[5 q\x1b[?25h") {
			t.Fatal("export did not restore terminal screen and cursor")
		}
	}
}

func TestTranscriptFocusUsesFullWidthBackgroundInsteadOfReverseVideo(t *testing.T) {
	row := highlightTranscriptRow("\x1b[31mhello\x1b[0m", 12)
	if strings.Contains(row, "\x1b[7m") || !strings.Contains(row, transcriptHighlightSeq()) || ansi.StringWidth(row) != 12 || !strings.Contains(row, "\x1b[0m"+transcriptHighlightSeq()) {
		t.Fatalf("expected full-width background highlight: %q width=%d", row, ansi.StringWidth(row))
	}
}

func TestReaderUsesCurrentChatAnchorAndSwapsPrompt(t *testing.T) {
	ed, out := withKeys(t, "kq")
	ed.BrowserPolicy = loadBrowserPolicy(t)
	ed.Transcript = func(int) string { return "one\ntwo\nthree\nfour" }
	ed.TranscriptEntryRow = func(width, visible int) int { return 1 }
	ed.ReadingPlaceholder = "‹ Reading session"
	modes := []bool{}
	ed.OnBrowseMode = func(on bool) { modes = append(modes, on) }
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	frame := out.String()
	if !strings.Contains(frame, "two") || !strings.Contains(frame, "four") {
		t.Fatalf("reader did not anchor to chat position: %q", frame)
	}
	if len(modes) != 2 || !modes[0] || modes[1] {
		t.Fatalf("browse mode transitions=%v", modes)
	}
}

func TestReaderHelpPreservesBlueBackground(t *testing.T) {
	theme.Set("blue")
	t.Cleanup(func() { theme.Set("default") })
	ed, out := withKeys(t, "q")
	ed.Color = true
	ed.BrowserPolicy = loadBrowserPolicy(t)
	ed.Transcript = func(int) string { return "conversation" }
	ed.TranscriptHelp = func() string { return "Reading session" }
	ed.out = (&FullScreen{}).BackgroundWriter(out)
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	frame := out.String()
	if strings.Contains(frame, "\x1b[0;"+theme.Current().Info+"mReading session") ||
		!strings.Contains(frame, "\x1b[39m\x1b["+theme.Current().Info+"mReading session") {
		t.Fatalf("reader help reset the background: %q", frame)
	}
}

func TestTranscriptVisualSelectionCopiesCharacters(t *testing.T) {
	ed, out := withKeys(t, "vjyq")
	ed.BrowserPolicy = loadBrowserPolicy(t)
	ed.Transcript = func(int) string { return "alpha\nbeta\ngamma\ndelta" }
	ed.TranscriptEntryRow = func(int, int) int { return 1 }
	var copied string
	ed.TranscriptCopy = func(text string) error { copied = text; return nil }
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	if copied != "beta\ng" {
		t.Fatalf("copied=%q", copied)
	}
	if !strings.Contains(out.String(), "\x1b]52;c;") {
		t.Fatal("OSC 52 clipboard write missing")
	}
}

func TestReaderMouseClickMovesCursorAndDragCopiesText(t *testing.T) {
	// Click the first row at column 2, then use Vim visual selection.
	ed, _ := withKeys(t, "\x1b[<0;2;1M\x1b[<0;2;1mvlyq")
	ed.BrowserPolicy = loadBrowserPolicy(t)
	ed.Transcript = func(int) string { return "abcd\nefgh" }
	ed.TranscriptEntryRow = func(int, int) int { return 0 }
	var copied string
	ed.TranscriptCopy = func(text string) error { copied = text; return nil }
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	if copied != "bc" {
		t.Fatalf("click/visual copied %q, want bc", copied)
	}

	ed, _ = withKeys(t, "\x1b[<0;2;1M\x1b[<32;3;2M\x1b[<0;3;2mq")
	ed.BrowserPolicy = loadBrowserPolicy(t)
	ed.Transcript = func(int) string { return "abcd\nefgh" }
	ed.TranscriptEntryRow = func(int, int) int { return 0 }
	copied = ""
	ed.TranscriptCopy = func(text string) error { copied = text; return nil }
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	if copied != "bcd\nefg" {
		t.Fatalf("drag copied %q", copied)
	}
}

func TestVimVisualAndVisualLineCopy(t *testing.T) {
	for _, tc := range []struct{ key, want string }{{"v", "beta\ng"}, {"V", "beta\ngamma\n"}} {
		ed, out := withKeys(t, tc.key+"jyq")
		ed.BrowserPolicy = loadBrowserPolicy(t)
		ed.Transcript = func(int) string { return "alpha\nbeta\ngamma\ndelta" }
		ed.TranscriptEntryRow = func(int, int) int { return 1 }
		var copied string
		ed.TranscriptCopy = func(s string) error { copied = s; return nil }
		if err := ed.browseTranscript(-1); err != nil {
			t.Fatal(err)
		}
		if copied != tc.want {
			t.Errorf("%s copied %q, want %q", tc.key, copied, tc.want)
		}
		if !strings.Contains(out.String(), "\x1b[2 q") || !strings.Contains(out.String(), "\x1b[5 q") {
			t.Errorf("%s did not use block cursor in visual mode and restore bar: %q", tc.key, out.String())
		}
	}
}

func TestReaderStartsAtCurrentChatEntryRow(t *testing.T) {
	ed, out := withKeys(t, "q")
	ed.BrowserPolicy = loadBrowserPolicy(t)
	var transcript strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&transcript, "entry-%02d\n", i)
	}
	ed.Transcript = func(int) string { return transcript.String() }
	ed.TranscriptEntryRow = func(width, visible int) int { return 10 }
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	frame := out.String()
	if !strings.Contains(frame, "entry-10") || strings.Contains(frame, "entry-59") {
		t.Fatalf("reader did not open around current viewport row: %q", frame)
	}
}

func TestReaderKeepsExistingAlternateScreen(t *testing.T) {
	ed, out := withKeys(t, "kq")
	ed.InAltScreen = true
	ed.BrowserPolicy = loadBrowserPolicy(t)
	ed.Transcript = func(int) string { return "one\ntwo\nthree" }
	restored := false
	ed.RestoreFrame = func() { restored = true }
	if err := ed.browseTranscript(-1); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "\x1b[?1049l") || !restored {
		t.Fatalf("reader left alternate screen: %q", out.String())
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
	if !strings.Contains(frame, styled) || strings.Count(frame, "\x1b[24;1H\x1b[2KModel and usage") != 1 || strings.Contains(frame, "\x1b[7m") ||
		!strings.Contains(frame, "\x1b[23;1H\x1b[2K\x1b[1;35m‹ \x1b[39m\x1b[36mArrows/jk move · JK page · e export") || strings.Contains(frame, "\x1b[?1049lq") ||
		!strings.HasPrefix(frame, "\x1b[?25l\x1b[?1049h\x1b[?25l") ||
		strings.Contains(frame, "\x1b[2J") ||
		strings.Count(frame, "Model and usage") != 1 ||
		strings.Count(frame, "\x1b[?25h") < 2 ||
		!strings.HasSuffix(frame, "\x1b[?1049l\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[5 q\x1b[?25h") {
		t.Fatalf("unexpected browser frames: %q", frame)
	}
}
