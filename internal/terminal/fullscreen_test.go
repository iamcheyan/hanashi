package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/theme"
)

func TestReserveKeepsComposerAndBodySeparate(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{}
	s := screen{out: &out, anchor: &a, bottom: func(int) []string { return []string{"status"} }, header: 1, composer: 4}
	if got := s.reserve(100, 30); got != 4 {
		t.Fatalf("composer rows = %d", got)
	}
	if a.topLines != 1 || a.composer != 4 || !strings.Contains(out.String(), "\x1b[2;25r") {
		t.Fatalf("region or anchors wrong: %q %+v", out.String(), a)
	}
	if s.BodyBottomRow() != 25 {
		t.Fatalf("body bottom = %d", s.BodyBottomRow())
	}
}

func TestBackgroundWriterKeepsFillAfterResets(t *testing.T) {
	theme.SetTheme(theme.Blue())
	t.Cleanup(func() { theme.Set("default") })
	var buf bytes.Buffer
	fs := &FullScreen{}
	w := fs.BackgroundWriter(&buf)
	if _, err := w.Write([]byte("a\x1b[0mb")); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.HasPrefix(got, themeBlueBackground()) || strings.Count(got, themeBlueBackground()) != 2 {
		t.Fatalf("background not re-applied after reset: %q", got)
	}
	if strings.Contains(got, "\x1b[0m[0m") {
		t.Fatalf("reset sequence corrupted: %q", got)
	}
}

func TestFullscreenEnablesAndRestoresMouseReporting(t *testing.T) {
	var out bytes.Buffer
	fs := &FullScreen{Out: &out}
	if err := fs.Enter(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b[?1000h") || !strings.Contains(out.String(), "\x1b[?1006h") {
		t.Fatalf("mouse reporting not enabled on entry: %q", out.String())
	}
	if err := fs.Leave(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b[?1000l") || !strings.Contains(out.String(), "\x1b[?1006l") {
		t.Fatalf("mouse reporting not restored on exit: %q", out.String())
	}
}

func TestRegionWriterResyncsToBodyBottom(t *testing.T) {
	var buf bytes.Buffer
	r := NewRegionWriter(&buf, func() int { return 25 })
	if _, err := r.Write([]byte("text\n")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(buf.String(), "\x1b[25;1H") {
		t.Fatalf("body output not anchored: %q", buf.String())
	}
	buf.Reset()
	_, _ = r.Write([]byte("more\n"))
	if strings.HasPrefix(buf.String(), "\x1b[25;1H") {
		t.Fatal("region writer resynced twice in a row")
	}
}

func TestBodyBufferKeepsRecentRows(t *testing.T) {
	var sink bytes.Buffer
	b := NewBodyBuffer(&sink, 3)
	_, _ = b.Write([]byte("one\ntwo\n"))
	_, _ = b.Write([]byte("three\nfour\n"))
	rows := b.Rows(10)
	if strings.Join(rows, ",") != "two,three,four" {
		t.Fatalf("rows = %v", rows)
	}
	if !strings.Contains(sink.String(), "four") {
		t.Fatal("body text was not forwarded")
	}
}

func TestBackgroundWriterTracksThemeSwitchAndLength(t *testing.T) {
	theme.Set("default")
	t.Cleanup(func() { theme.Set("default") })
	var out bytes.Buffer
	w := (&FullScreen{}).BackgroundWriter(&out)
	theme.Set("blue")
	p := []byte("hello\x1b[0m")
	n, err := w.Write(p)
	if err != nil || n != len(p) || !strings.Contains(out.String(), "48;2;0;0;135") {
		t.Fatalf("write = %d, %v, %q", n, err, out.String())
	}
}

func TestFullscreenCompletionAboveCommandLine(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{}
	s := screen{out: &out, fd: -1, anchor: &a, composer: 1,
		bottom:      func(int) []string { return []string{"status"} },
		suggestions: []Completion{{Label: "/theme"}, {Label: "/settings"}}}
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "\x1b[26;2H") || !strings.Contains(got, "/theme") || !strings.Contains(got, "╭") || a.composer != 1 {
		t.Fatalf("completion should float above the unchanged composer: %q anchor=%+v", got, a)
	}
	if strings.Contains(got, "\x1b[26;2H\x1b[2K") {
		t.Fatalf("completion repaint must not clear the rest of the transcript row: %q", got)
	}
}

func TestClosingCompletionRestoresCoveredTranscript(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{height: 30, lines: 1, active: true}
	restored := 0
	s := screen{out: &out, fd: -1, anchor: &a, composer: 1,
		bottom:      func(int) []string { return []string{"status"} },
		restore:     func() { restored++ },
		suggestions: []Completion{{Label: "/theme"}, {Label: "/settings"}}}
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	s.suggestions = nil
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if restored != 1 || s.popupHeight != 0 {
		t.Fatalf("closing completion did not restore transcript: restored=%d popupHeight=%d", restored, s.popupHeight)
	}
}

func TestResizingCompletionRestoresUnderlyingFrameAndDraft(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{height: 30, lines: 1, active: true}
	s := screen{out: &out, fd: -1, anchor: &a, composer: 1,
		bottom:      func(int) []string { return []string{"status"} },
		restore:     func() { out.WriteString("RESTORE_FRAME") },
		suggestions: []Completion{{Label: "/one"}}}
	if err := s.redraw(prompt, cellsFor("draft"), len(cellsFor("draft")), nil); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	for i := 0; i < 12; i++ {
		s.suggestions = append(s.suggestions, Completion{Label: fmt.Sprintf("/command-%02d", i)})
	}
	if err := s.redraw(prompt, cellsFor("draft"), len(cellsFor("draft")), nil); err != nil {
		t.Fatal(err)
	}
	frame := out.String()
	marker := strings.LastIndex(frame, "RESTORE_FRAME")
	if marker < 0 || !strings.Contains(frame[marker:], "draft") {
		t.Fatalf("resized popup did not restore draft over the repainted frame: %q", frame)
	}
}

func TestFloatingSuggestionPopupOnlyRepaintsChangedRows(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{height: 30, lines: 1, active: true}
	s := screen{out: &out, fd: -1, anchor: &a, composer: 1, bottom: func(int) []string { return []string{"status"} }, suggestions: []Completion{{Label: "/one"}, {Label: "/two"}}}
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	first := out.Len()
	out.Reset()
	s.selected = 1
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if out.Len() >= first {
		t.Fatalf("selection repaint rewrote full frame: %d >= %d; %q", out.Len(), first, out.String())
	}
}

func TestFloatingSuggestionPopupSizesToContentAndCapsWidth(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{height: 30, lines: 1, active: true}
	s := screen{out: &out, fd: -1, anchor: &a, composer: 1, color: true,
		bottom:      func(int) []string { return []string{"status"} },
		suggestions: []Completion{{Label: "/short tiny"}, {Label: "/a-very-long-command-name with a useful description"}}}
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if s.popupWidth < 40 || s.popupWidth > 72 || s.popupHeight != 4 {
		t.Fatalf("popup geometry %dx%d", s.popupWidth, s.popupHeight)
	}
	if !strings.Contains(out.String(), "╭") || !strings.Contains(out.String(), "/short") {
		t.Fatalf("floating popup missing: %q", out.String())
	}
}

func TestFloatingSuggestionPopupScrollsAndClears(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{height: 20, lines: 1, active: true}
	s := screen{out: &out, fd: -1, anchor: &a, composer: 1, color: true, bottom: func(int) []string { return []string{"status"} }}
	for i := 0; i < 30; i++ {
		s.suggestions = append(s.suggestions, Completion{Label: fmt.Sprintf("/command-%02d Description", i)})
	}
	s.selected = 0
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if s.popupHeight > 12 || s.popupHeight < 4 {
		t.Fatalf("popup height should be capped to available rows: %d", s.popupHeight)
	}
	s.selected = 29
	out.Reset()
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if s.popupScroll == 0 || !strings.Contains(out.String(), "/command-29") {
		t.Fatalf("popup failed to follow selection: scroll=%d output=%q", s.popupScroll, out.String())
	}
	s.suggestions = nil
	out.Reset()
	if err := s.redraw(prompt, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if s.popupHeight != 0 || !strings.Contains(out.String(), "\x1b[2K") {
		t.Fatalf("popup did not clear: %q", out.String())
	}
}

func themeBlueBackground() string {
	theme.SetTheme(theme.Blue())
	return themeBackgroundSeq()
}

func TestCompletionRestoresOnlyFootprintOnResizeAndClose(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{height: 30, lines: 1, active: true}
	type rect struct{ top, left, width, height int }
	var restored []rect
	s := screen{out: &out, fd: -1, anchor: &a, composer: 1,
		bottom:        func(int) []string { return []string{"status"} },
		restore:       func() { t.Fatal("completion must not clear the whole frame") },
		restoreRegion: func(top, left, width, height int) { restored = append(restored, rect{top, left, width, height}) },
		suggestions:   []Completion{{Label: "/one"}}}
	if err := s.redraw(prompt, cellsFor("draft"), 5, nil); err != nil {
		t.Fatal(err)
	}
	first := rect{s.popupTop, s.popupLeft, s.popupWidth, s.popupHeight}
	s.suggestions = append(s.suggestions, Completion{Label: "/two"})
	if err := s.redraw(prompt, cellsFor("draft"), 5, nil); err != nil {
		t.Fatal(err)
	}
	second := rect{s.popupTop, s.popupLeft, s.popupWidth, s.popupHeight}
	s.suggestions = nil
	if err := s.redraw(prompt, cellsFor("draft"), 5, nil); err != nil {
		t.Fatal(err)
	}
	if len(restored) != 2 || restored[0] != first || restored[1] != second {
		t.Fatalf("restored rectangles = %v; want %v, %v", restored, first, second)
	}
}

func TestCompletionScrollbarTracksSelectionAndPreservesSGRReset(t *testing.T) {
	var out bytes.Buffer
	s := screen{out: &out, composer: 1}
	for i := 0; i < 30; i++ {
		s.suggestions = append(s.suggestions, Completion{Label: fmt.Sprintf("/cmd-%d", i)})
	}
	if err := s.drawPopup(nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	first := scrollbarRows(s.popupRows)
	if len(first) == 0 || first[0] != 1 {
		t.Fatalf("first selection thumb should start at top border row: %v", first)
	}
	for _, row := range first {
		if !strings.HasSuffix(s.popupRows[row], "\x1b[0m") || !strings.Contains(s.popupRows[row], "\x1b[1;") {
			t.Fatalf("corrupt scrollbar reset or misaligned thumb: %q", s.popupRows[row])
		}
	}
	s.selected = len(s.suggestions) - 1
	if err := s.drawPopup(nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	last := scrollbarRows(s.popupRows)
	if len(last) == 0 || last[len(last)-1] != len(s.popupRows)-2 {
		t.Fatalf("last selection thumb should end at bottom border row: rows=%v popup=%d", last, len(s.popupRows))
	}
	for _, row := range last {
		if !strings.HasSuffix(s.popupRows[row], "\x1b[0m") || !strings.Contains(s.popupRows[row], "\x1b[1;") {
			t.Fatalf("corrupt scrollbar reset or misaligned thumb: %q", s.popupRows[row])
		}
	}
}

func TestCompletionPopupUsesRoundedWhiteBorder(t *testing.T) {
	var out bytes.Buffer
	s := screen{out: &out, composer: 1}
	s.suggestions = []Completion{{Label: "/one"}, {Label: "/two"}}
	if err := s.drawPopup(nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.popupRows[0], "╭") || !strings.Contains(s.popupRows[len(s.popupRows)-1], "╰") {
		t.Fatalf("popup corners are not rounded: %#v", s.popupRows)
	}
	if !strings.Contains(s.popupRows[0], "\x1b[37;") {
		t.Fatalf("popup border should use white foreground: %q", s.popupRows[0])
	}
}

func scrollbarRows(rows []string) []int {
	var result []int
	for i, row := range rows {
		if strings.Contains(row, "█") {
			result = append(result, i)
		}
	}
	return result
}
