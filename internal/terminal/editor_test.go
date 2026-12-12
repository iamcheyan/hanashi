package terminal

import (
	"bytes"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/theme"
)

func withKeys(t *testing.T, keys string) (*Editor, *bytes.Buffer) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	if _, err := io.WriteString(w, keys); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var out bytes.Buffer
	return New(r, &out), &out
}

func TestEscapeCancelsRecentWheelBurstAndSuppressesBufferedWheels(t *testing.T) {
	cancelled := 0
	ed := &Editor{lastWheelEvent: time.Now(), OnCancelScroll: func() { cancelled++ }}
	if !ed.wheelScrollInterrupted(0x1b) || cancelled != 1 {
		t.Fatalf("Esc should cancel a recent wheel burst: cancelled=%d", cancelled)
	}
	if !ed.wheelScrollInterrupted(keyWheelUp) || !ed.lastWheelEvent.IsZero() {
		t.Fatal("queued wheel packets should be ignored after Esc")
	}
	ed.wheelSuppressedUntil = time.Time{}
	ed.lastWheelEvent = time.Now().Add(-time.Second)
	if ed.wheelScrollInterrupted(0x1b) || cancelled != 1 {
		t.Fatal("Esc after the wheel burst should keep its normal action")
	}
}

func requireParts(t *testing.T, got []Part, err error, want ...Part) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, %v; want %#v", got, err, want)
	}
}

func TestBrowserPolicyDoesNotChangeNoninteractiveEditing(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		ed, out := withKeys(t, "\x1b\x1b[Aj\r")
		ed.VimMode = true
		if enabled {
			ed.BrowserPolicy = loadBrowserPolicy(t)
		}
		ed.Transcript = func(int) string {
			t.Fatal("noninteractive editor entered the browser")
			return ""
		}
		ed.Remember("previous")
		parts, err := ed.Read(nil, nil, nil)
		requireParts(t, parts, err, Part{Text: "previousj"})
		if strings.Contains(out.String(), "\x1b[?1049h") {
			t.Fatal("noninteractive editor switched screens")
		}
	}
}

func TestMouseWheelScrollsTranscriptWhileCommandSuggestionsAreOpen(t *testing.T) {
	ed, _ := withKeys(t, "/\x1b[<64;12;8M")
	ed.Suggest = func(query string) []Completion {
		if query == "/" {
			return []Completion{{Label: "/help", Value: "/help"}, {Label: "/history", Value: "/history"}}
		}
		return nil
	}
	var scrolled int
	ed.OnScrollLines = func(lines int) { scrolled += lines }
	_, _ = ed.Read(nil, nil, nil) // EOF follows the wheel event.
	if scrolled != 3 {
		t.Fatalf("mouse wheel was consumed by completion menu: scroll=%d", scrolled)
	}
}

func TestPlaceholderUsesMutedThemeColor(t *testing.T) {
	theme.SetTheme(theme.Blue())
	t.Cleanup(func() { theme.Set("default") })
	_, out := withKeys(t, "")
	s := screen{out: out, fd: -1, color: true, placeholder: "Ask a question"}
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b["+theme.Current().Muted+"mAsk a question") {
		t.Fatalf("placeholder should use the theme's muted color: %q", out.String())
	}
}

func TestPlaceholderUsesCompactPromptWithoutPrintingCursorGlyph(t *testing.T) {
	_, out := withKeys(t, "")
	s := screen{out: out, fd: -1, placeholder: "Ask a question or describe a task"}
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, PromptPrefix) || !strings.Contains(got, s.placeholder) || strings.Contains(got, "│") {
		t.Fatalf("prompt/placeholder output = %q", got)
	}
}

func TestMultilineEditAndBracketedPaste(t *testing.T) {
	ed, out := withKeys(t, "日本\x1b[D語\x1b[F\x1b\r二\x1b[200~\r\n三\r四\x07\x03\x1b[201~\r")
	parts, err := ed.Read(nil, func() (chat.Image, error) {
		t.Fatal("bracketed text paste must not invoke clipboard callback")
		return chat.Image{}, nil
	}, nil)
	requireParts(t, parts, err, Part{Text: "日語本\n二\n三\n四"})
	if !strings.Contains(out.String(), PromptPrefix) || strings.Contains(out.String(), "You") {
		t.Fatalf("unexpected prompt: %q", out.String())
	}
}

func TestMultilinePasteIsAtomicAndExpandable(t *testing.T) {
	payload := "中\n\t日本\nEnglish\nfour\nfive\nsix\nseven\neight\nnine\nten\neleven\n"
	for _, tc := range []struct {
		name, keys string
		want       []Part
		echo       string
	}{
		{"kept", "\r", []Part{{Text: "left"}, {Paste: &payload}, {Text: "right"}}, "left" + payload + "right"},
		{"backspace", "\x7f\r", []Part{{Text: "leftright"}}, "leftright"},
		{"delete", "\x1b[D\x1b[3~\r", []Part{{Text: "leftright"}}, "leftright"},
		{"expand", "\x18\x05!\r", []Part{{Text: "left" + payload + "!right"}}, "left" + payload + "!right"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ed, out := withKeys(t, strings.Repeat("\x1b[D", 5)+"\x1b[200~"+payload+"\x1b[201~"+tc.keys)
			parts, err := ed.Read([]Part{{Text: "leftright"}}, nil, nil)
			requireParts(t, parts, err, tc.want...)
			if want := prompt + tc.echo + "\n"; out.String() != want {
				t.Fatalf("submitted text = %q, want %q", out.String(), want)
			}
		})
	}
}

func TestPastedStyledTextDropsTerminalEscapes(t *testing.T) {
	payload := "bold\nlink\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\neleven"
	ed, _ := withKeys(t, "\x1b[200~\x1b[1mbold\x1b[0m\r\n\x1b]8;;https://example.com\x07link\x1b]8;;\x07\r\nthree\r\nfour\r\nfive\r\nsix\r\nseven\r\neight\r\nnine\r\nten\r\neleven\x1b[201~\r")
	parts, err := ed.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Paste: &payload})
}

func TestLongSingleLinePasteAndImageStaySeparate(t *testing.T) {
	payload := strings.Repeat("x", 1001)
	img := chat.Image{Name: "fixture.png"}
	ed, out := withKeys(t, "\x07\x1b[200~"+payload+"\x1b[201~\r")
	parts, err := ed.Read(nil, func() (chat.Image, error) { return img, nil }, nil)
	requireParts(t, parts, err, Part{Image: &img}, Part{Paste: &payload})
	if want := prompt + "[Image #1]" + payload + "\n"; out.String() != want {
		t.Fatalf("submitted text = %q, want %q", out.String(), want)
	}
}

func TestPasteHistoryRestoresTextWithoutDuplicatingPayload(t *testing.T) {
	payload := "one\ntwo"
	ed, _ := withKeys(t, "\x1b[A\r")
	ed.Remember("past\nmessage")
	parts, err := ed.Read([]Part{{Paste: &payload}}, nil, nil)
	requireParts(t, parts, err, Part{Text: "past\nmessage"})
}

func TestUnicodeBackspaceRemovesGrapheme(t *testing.T) {
	ed, _ := withKeys(t, "a👩‍💻\x7fe\u0301\x7f\r")
	parts, err := ed.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Text: "a"})
}

func TestAtomicImagesAndMiddleInsertion(t *testing.T) {
	old := chat.Image{Name: "old.png"}
	fresh := chat.Image{Name: "fresh.png"}
	for _, tt := range []struct {
		name, keys string
		want       []Part
	}{
		{"kept in order", "\x1b[D\x07\r", []Part{{Text: "a"}, {Image: &old}, {Image: &fresh}, {Text: "b"}}},
		{"backspace and Delete", "\x1b[D\x7f\x07\x1b[D\x1b[3~\r", []Part{{Text: "ab"}}},
		{"chord drops newest even before old", "\x1b[D\x1b[D\x07\x18\x04\r", []Part{{Text: "a"}, {Image: &old}, {Text: "b"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ed, out := withKeys(t, tt.keys)
			ed.ImageLabel = func(img chat.Image) string { return "【画像 " + img.Name + "】" }
			calls := 0
			parts, err := ed.Read([]Part{{Text: "a"}, {Image: &old}, {Text: "b"}}, func() (chat.Image, error) {
				calls++
				return fresh, nil
			}, nil)
			requireParts(t, parts, err, tt.want...)
			if calls != 1 || strings.Contains(out.String(), "【画像 fresh.png】") != (tt.name == "kept in order") {
				t.Fatalf("callback count %d; output %q", calls, out.String())
			}
		})
	}
}

func TestHistoryArrowsRecallPromptsOnly(t *testing.T) {
	ed, _ := withKeys(t, "\x1b[A\x1b[A\r\x1b[A\x1b[A\x1b[B\r\x1b[A\x1b[B\r\x12/help\r\r")
	ed.RememberCommand("/model")
	ed.Remember("first prompt")
	ed.RememberCommand("/help")
	ed.Remember("second prompt")
	ed.RememberCommand("/tokens")
	for _, want := range []string{"first prompt", "second prompt", "draft", "/help"} {
		parts, err := ed.Read([]Part{{Text: "draft"}}, nil, nil)
		requireParts(t, parts, err, Part{Text: want})
	}
}

func TestHistoryArrowsKeepOriginalPasteLayout(t *testing.T) {
	payload := strings.Repeat("引用の行\n", 11)
	prompt := []Part{{Text: "before "}, {Paste: &payload}, {Text: " after"}}
	ed, _ := withKeys(t, "\x1b[A\x1b[A\x1b[B\r")
	ed.Remember("older prompt")
	ed.RememberPrompt("before "+payload+" after", prompt)
	parts, err := ed.Read(nil, nil, nil)
	requireParts(t, parts, err, prompt...)
	ed, _ = withKeys(t, "\x1b[A"+strings.Repeat("\x1b[D", len(" after"))+"\x18\x05\r")
	ed.RememberPrompt("before "+payload+" after", prompt)
	parts, err = ed.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Text: "before " + payload + " after"})
}

func TestRestoredHistoryFoldsLongPromptWithoutChangingText(t *testing.T) {
	payload := "//" + strings.Repeat("文", 1001)
	ed, _ := withKeys(t, "\x1b[A\r")
	ed.ResetHistory([]string{payload}, func(text string) string { return "/" + text })
	parts, err := ed.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Paste: &payload})
}

func TestHistorySearchAndReuse(t *testing.T) {
	ed, _ := withKeys(t, "\x1b[A\x1b[A\x1b[B\x1b[B\r\x12猫\x12\r!\r\x03\x04")
	img := chat.Image{Name: "keep.png"}
	ed.Remember("older 猫")
	ed.Remember("newer 猫")
	parts, err := ed.Read([]Part{{Text: "draft"}, {Image: &img}}, nil, nil)
	requireParts(t, parts, err, Part{Text: "draft"}, Part{Image: &img})
	parts, err = ed.Read([]Part{{Image: &img}}, nil, nil)
	requireParts(t, parts, err, Part{Text: "older 猫!"}, Part{Image: &img})
	if parts, err = ed.Read(nil, nil, nil); len(parts) != 0 || !errors.Is(err, ErrInterrupted) {
		t.Fatalf("expected interruption, got %v, %v", parts, err)
	}
	if _, err := ed.Read(nil, nil, nil); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestPasteErrorPreservesDraft(t *testing.T) {
	ed, _ := withKeys(t, "a\x07b\r")
	want := errors.New("clipboard error")
	var seen error
	parts, err := ed.Read(nil, func() (chat.Image, error) { return chat.Image{}, want }, func(err error) { seen = err })
	requireParts(t, parts, err, Part{Text: "ab"})
	if seen != want {
		t.Fatalf("callback error = %v, want %v", seen, want)
	}
}

func TestTabCompletionAndEmptyCtrlCAndFilterOptions(t *testing.T) {
	ed, _ := withKeys(t, "/to\t\r")
	ed.Complete = func(cur string) (string, []string) {
		if cur == "/to" {
			return "/tokens ", nil
		}
		return "", nil
	}
	parts, err := ed.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Text: "/tokens "})

	ed2, _ := withKeys(t, "\x03")
	_, err = ed2.Read(nil, nil, nil)
	if !errors.Is(err, ErrInterruptedEmpty) || !errors.Is(err, ErrInterrupted) {
		t.Fatalf("expected ErrInterruptedEmpty wrapping ErrInterrupted, got %v", err)
	}

	got := filterOptionIndices([]string{"Qwen4-35B-A3B", "Claude Sonnet 4.5", "DeepSeek V3"}, "qwen 35")
	if !reflect.DeepEqual(got, []int{0}) {
		t.Fatalf("filterOptionIndices = %v, want [0]", got)
	}

	// Ctrl+O and Ctrl+T fire without discarding the typed draft.
	ed3, _ := withKeys(t, "hel\x0f\x14lo\r")
	var hotkeys []byte
	ed3.OnHotkey = func(k byte) (string, bool) {
		hotkeys = append(hotkeys, k)
		return "toggled", true
	}
	parts, err = ed3.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Text: "hello"})
	if !reflect.DeepEqual(hotkeys, []byte{15, 20}) {
		t.Fatalf("hotkeys = %v, want [15 20]", hotkeys)
	}
}

func TestLiveCommandSuggestions(t *testing.T) {
	for _, test := range []struct{ keys, want string }{
		{"/s\r", "/session"},
		{"/s\x1b[B\r", "/settings"},
		{"/s\x1b[A\r", "/settings"},
		{"/s\t extra\r", "/session extra"},
		{"/s\x1b\t\r", "/session"},
		{"/s\x1bX\r", "/sX"},
	} {
		t.Run(test.keys, func(t *testing.T) {
			ed, _ := withKeys(t, test.keys)
			ed.Suggest = func(text string) []Completion {
				if text == "/s" {
					return []Completion{{Value: "/session", Label: "/session Info"}, {Value: "/settings", Label: "/settings Settings"}}
				}
				return nil
			}
			parts, err := ed.Read(nil, nil, nil)
			requireParts(t, parts, err, Part{Text: test.want})
		})
	}
}

func TestTransientSlashCommandSkipsTranscriptAndCarriesMarker(t *testing.T) {
	ed, out := withKeys(t, "/model\r")
	ed.IsTransientCommand = func(text string) bool { return text == "/model" }
	parts, err := ed.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Text: "/model", Transient: true})
	if strings.Contains(out.String(), "/model") {
		t.Fatalf("transient command was echoed into the transcript: %q", out.String())
	}
}

func TestResetSessionRecall(t *testing.T) {
	ed, _ := withKeys(t, "\x1b[A\r")
	ed.Remember("old session")
	ed.ResetHistory([]string{"restored first", "restored last"}, func(text string) string { return text })
	parts, err := ed.Read(nil, nil, nil)
	requireParts(t, parts, err, Part{Text: "restored last"})
}

func TestSessionSearchModes(t *testing.T) {
	options := []string{"Qwen conversation about node CVE", "node separated CVE", "中文消息"}
	for _, test := range []struct {
		query string
		want  []int
	}{
		{"qwn", []int{0}}, {"\"node CVE\"", []int{0}}, {"re:node.*CVE", []int{0, 1}},
		{"re:(?-i)CVE", []int{0, 1}}, {"re:[", []int{}}, {"中消", []int{2}},
	} {
		got := filterOptionIndices(options, test.query)
		if !slices.Equal(got, test.want) {
			t.Errorf("query %q got %v want %v", test.query, got, test.want)
		}
	}
}

func TestCompletionMenuDrawAndCleanup(t *testing.T) {
	var out bytes.Buffer
	s := screen{out: &out, fd: -1, suggestions: []Completion{
		{Value: "/session", Label: "/session Info"},
		{Value: "/settings", Label: "/settings Settings"},
	}, selected: 1}
	if err := s.redraw(prompt, cellsFor("/s"), 2, func(cell) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if s.menuRows != 2 || s.rows != 3 || s.row != 0 || !strings.Contains(out.String(), "→ /settings Settings") {
		t.Fatalf("menu state = %+v, output = %q", s, out.String())
	}
	out.Reset()
	if err := s.finish(); err != nil {
		t.Fatal(err)
	}
	if s.rows != 0 || s.menuRows != 0 || strings.Count(out.String(), "\x1b[2K") != 2 {
		t.Fatalf("menu cleanup = %+v, output = %q", s, out.String())
	}
}

func TestWordAndLineEditingShortcuts(t *testing.T) {
	for _, tc := range []struct{ keys, want string }{
		{"one 世界\x17!\x19\r", "one !世界"},
		{"one two\x1bb\x1bd!\r", "one !"},
		{"one two\x1b[1;5DX\x1b[1;3CY\r", "one XtwoY"},
		{"one two\x1bb\x15!\x19\r", "!one two"},
		{"one two\x1bb\x0b!\x19\r", "one !two"},
		{"one\x1b[13;2utwo\r", "one\ntwo"},
	} {
		t.Run(tc.keys, func(t *testing.T) {
			ed, _ := withKeys(t, tc.keys)
			parts, err := ed.Read(nil, nil, nil)
			requireParts(t, parts, err, Part{Text: tc.want})
		})
	}
}
