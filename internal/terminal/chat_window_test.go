package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
)

func TestChatWindowAppendsStreamingRowsAndScrollsIndependently(t *testing.T) {
	var out bytes.Buffer
	w, h, top := 80, 5, 2
	v := NewChatWindow(&out, func() (int, int, int) { return w, top, h })
	_, _ = v.Write([]byte("one\ntwo\nthree\n"))
	out.Reset()
	v.SetLive([]string{"reply one", "reply two"})
	first := out.String()
	if !strings.Contains(first, "one") || !strings.Contains(first, "reply one") || !strings.Contains(first, "reply two") {
		t.Fatalf("viewport lost transcript/live tail: %q", first)
	}
	out.Reset()
	v.SetReading(true)
	v.Scroll(1)
	if status := v.BrowseStatus(); !strings.Contains(status, "Browsing history") || !strings.Contains(status, "PgDn") {
		t.Fatalf("scroll status = %q", status)
	}
	if strings.Contains(out.String(), "↑ 浏览历史") {
		t.Fatalf("scroll hint should not consume a transcript row: %q", out.String())
	}
	out.Reset()
	v.Scroll(0)
	if status := v.BrowseStatus(); status != "" {
		t.Fatalf("tail status did not clear: %q", status)
	}
}

func TestToolCardsCollapseAndExpandTogether(t *testing.T) {
	var out bytes.Buffer
	v := NewChatWindow(&out, func() (int, int, int) { return 80, 1, 30 })
	v.StartToolCard("read-1", "read src/main.go", `{"path":"src/main.go"}`, 10, false)
	lines := make([]string, 12)
	for i := range lines {
		lines[i] = fmt.Sprintf("source line %02d", i+1)
	}
	v.UpdateToolCard("read-1", strings.Join(lines, "\n"), 1500*time.Millisecond, false, true)
	v.StartToolCard("grep-2", `grep "TODO"`, "{\n  \"pattern\": \"TODO\"\n}", 10, false)
	v.UpdateToolCard("grep-2", "match one\nmatch two", 250*time.Millisecond, false, true)

	collapsed := v.Transcript(80)
	if !strings.Contains(collapsed, "... (2 more lines, Ctrl+O to expand)") || strings.Contains(collapsed, "source line 11") {
		t.Fatalf("tool output should be compact by default: %q", collapsed)
	}
	if !strings.Contains(collapsed, "read src/main.go") || !strings.Contains(collapsed, `grep "TODO"`) || !strings.Contains(collapsed, "Took 1.5s") {
		t.Fatalf("cards should retain tool details and duration: %q", collapsed)
	}
	v.ToggleToolsExpanded()
	expanded := v.Transcript(80)
	if !strings.Contains(expanded, "source line 12") || !strings.Contains(expanded, `"pattern": "TODO"`) || !strings.Contains(expanded, "Ctrl+O to collapse") {
		t.Fatalf("global expansion should reveal all card details: %q", expanded)
	}
	v.ToggleToolsExpanded()
	if strings.Contains(v.Transcript(80), "source line 11") {
		t.Fatal("global collapse should apply to existing cards")
	}
}

func TestQueuedWheelScrollCanBeCancelled(t *testing.T) {
	var out bytes.Buffer
	v := NewChatWindow(&out, func() (int, int, int) { return 80, 1, 6 })
	_, _ = v.Write([]byte("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"))
	v.QueueScrollLines(3)
	v.CancelPendingScroll()
	time.Sleep(50 * time.Millisecond)
	v.mu.Lock()
	offset := v.offset
	v.mu.Unlock()
	if offset != 0 {
		t.Fatalf("cancelled scroll moved viewport to %d", offset)
	}
	v.QueueScrollLines(2)
	time.Sleep(60 * time.Millisecond)
	v.mu.Lock()
	offset = v.offset
	v.mu.Unlock()
	if offset != 2 {
		t.Fatalf("queued wheel steps were not coalesced: offset=%d", offset)
	}
}

func TestTranscriptRestoreFlushesWheelBeforeChangingViewport(t *testing.T) {
	var out bytes.Buffer
	v := NewChatWindow(&out, func() (int, int, int) { return 80, 1, 6 })
	_, _ = v.Write([]byte("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"))
	v.QueueScrollLines(3)
	// Mimic the generation-end restore: it must consume any queued wheel input
	// before calculating and installing the transcript position.
	v.SetTranscriptTop(0, 80)
	time.Sleep(60 * time.Millisecond)
	v.mu.Lock()
	offset := v.offset
	v.mu.Unlock()
	if offset != 4 {
		t.Fatalf("late wheel timer changed restored viewport: offset=%d, want 4", offset)
	}
}

func TestRestoreRegionPreservesViewportAndOnlyWritesAffectedRows(t *testing.T) {
	var out bytes.Buffer
	v := NewChatWindow(&out, func() (int, int, int) { return 80, 2, 6 })
	_, _ = v.Write([]byte("abcdefghij\nsecond row\nthird row\nfourth row\nfifth row\nsixth row\n"))
	v.ScrollLines(1)
	offset := v.offset
	v.SetReading(true)
	out.Reset()
	v.RestoreRegion(2, 3, 4, 1)
	got := out.String()
	if !strings.Contains(got, "\x1b[2;1H") || !strings.Contains(got, "abcdefghij") {
		t.Fatalf("covered cells not restored: %q", got)
	}
	if strings.Contains(got, "\x1b[2J") || strings.Contains(got, "\x1b[2K") || strings.Contains(got, "second row") || v.offset != offset {
		t.Fatalf("restoring overlay damaged viewport: %q offset=%d", got, v.offset)
	}
}

func TestDragSelectionKeepsLiveViewportStableUntilRelease(t *testing.T) {
	var out bytes.Buffer
	v := NewChatWindow(&out, func() (int, int, int) { return 80, 1, 3 })
	v.SetLive([]string{"live first", "live second", "live third"})
	before := v.ScreenRows()
	v.SelectScreenRange(true, 0, 0, 0, 3)
	v.SetLive([]string{"replacement", "new second", "new third", "new fourth"})
	if got := v.ScreenRows(); !strings.Contains(got[0], "live") {
		t.Fatalf("stream moved selection: %q", got)
	}
	if before[0] != "live first" {
		t.Fatalf("live snapshot=%q", before)
	}
	v.SelectScreenRange(false, 0, 0, 0, 0)
	if got := v.ScreenRows(); got[0] != "new second" {
		t.Fatalf("release did not refresh: %q", got)
	}
}

func TestChatWindowSplitEscapesAndResize(t *testing.T) {
	var out bytes.Buffer
	width := 40
	v := NewChatWindow(&out, func() (int, int, int) { return width, 2, 8 })
	for _, chunk := range []string{"\x1b[31", "mhello\x1b]0;private-title", "\a world\n"} {
		_, _ = v.Write([]byte(chunk))
	}
	if strings.Contains(out.String(), "private-title") || !strings.Contains(out.String(), "hello") {
		t.Fatalf("escape parsing: %q", out.String())
	}
	out.Reset()
	width = 8
	v.Paint(false)
	if !strings.Contains(out.String(), "hello w") || !strings.Contains(out.String(), "orld") {
		t.Fatalf("resize lost wrapped content: %q", out.String())
	}
}

func TestChatWindowBrowsePositionTracksVisibleTop(t *testing.T) {
	var out bytes.Buffer
	width, height, top := 40, 6, 2
	v := NewChatWindow(&out, func() (int, int, int) { return width, top, height })
	_, _ = v.Write([]byte("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"))
	first, total := v.BrowsePosition(width)
	if first != total-(height-top+1) {
		t.Fatalf("tail position=(%d,%d)", first, total)
	}
	v.Scroll(1)
	scrolled, _ := v.BrowsePosition(width)
	if scrolled != max(0, first-(height-top)) {
		t.Fatalf("scrolled position=%d, want %d", scrolled, max(0, first-(height-top)))
	}
}

func TestChatWindowCanRestoreTranscriptTop(t *testing.T) {
	var out bytes.Buffer
	width, height, top := 64, 22, 2
	v := NewChatWindow(&out, func() (int, int, int) { return width, top, height })
	for i := 0; i < 90; i++ {
		_, _ = fmt.Fprintf(v, "HISTORY-LINE-%03d\n", i)
	}
	want := 31
	v.SetTranscriptTop(want, width)
	got, _ := v.BrowsePosition(width)
	if got != want {
		t.Fatalf("restored top=%d, want %d", got, want)
	}
	v.SetReading(true)
	v.SetTranscriptTop(44, width)
	v.SetReading(false)
	got, _ = v.BrowsePosition(width)
	if got != 44 {
		t.Fatalf("reader top was not synchronized on return: got %d, want 44", got)
	}
}

func TestStreamingKeepsScrolledViewportAndFollowsTail(t *testing.T) {
	var out bytes.Buffer
	v := NewChatWindow(&out, func() (int, int, int) { return 40, 1, 4 })
	_, _ = v.Write([]byte("one\ntwo\nthree\nfour\nfive\nsix\n"))
	v.SetLive([]string{"live one", "live two"})
	v.ScrollLines(3)
	want := v.ScrolledTop()
	v.SetLive([]string{"live one", "live two", "live three", "live four"})
	if got := v.ScrolledTop(); got != want {
		t.Fatalf("growing stream moved viewport: got %d want %d", got, want)
	}
	v.SetLive([]string{"live one"})
	if got := v.ScrolledTop(); got != want {
		t.Fatalf("shrinking stream moved viewport: got %d want %d", got, want)
	}
	v.Scroll(0)
	v.SetLive([]string{"live one", "live two"})
	if got := v.ScrolledTop(); got != -1 {
		t.Fatalf("tail follow stopped: top=%d", got)
	}
}

func TestChatWindowIgnoresCursorControlInOutput(t *testing.T) {
	var out bytes.Buffer
	v := NewChatWindow(&out, func() (int, int, int) { return 40, 2, 8 })
	_, _ = v.Write([]byte("first\r\x1b[2Ksecond\n"))
	if strings.Contains(out.String(), "\r\x1b[2Ksecond") || !strings.Contains(out.String(), "second") || strings.Contains(out.String(), "first") {
		t.Fatalf("output control leaked or line replacement failed: %q", out.String())
	}
}

func TestScreenCellSliceClipsWideGlyphsWithoutChangingColumns(t *testing.T) {
	for _, tt := range []struct {
		row        string
		start, end int
		want       string
	}{
		{"ab界cd", 3, 6, " cd"},
		{"ab界cd", 0, 3, "ab "},
		{"中文日本語", 1, 7, " 文日 "},
		{"x👩‍💻y", 2, 5, " y "},
		{"short", 8, 11, "   "},
	} {
		got := screenCellSlice(tt.row, tt.start, tt.end)
		if plain := ansi.Strip(got); plain != tt.want || ansi.StringWidth(got) != tt.end-tt.start {
			t.Errorf("slice(%q,%d,%d)=%q width=%d; want %q", tt.row, tt.start, tt.end, plain, ansi.StringWidth(got), tt.want)
		}
	}
}

func TestOverlayComposesWideEdgesAndRestoresFullGlyphs(t *testing.T) {
	theme.Set("blue")
	t.Cleanup(func() { theme.Set("default") })
	var out bytes.Buffer
	v := NewChatWindow((&FullScreen{}).BackgroundWriter(&out), func() (int, int, int) { return 20, 2, 3 })
	v.SetLive([]string{"中文日本語中文日本", "second row"})
	original := append([]string(nil), v.previous...)
	out.Reset()
	v.PaintOverlay(2, 2, []string{"[menu]"})
	got := out.String()
	if !strings.Contains(ansi.Strip(got), " [menu] 語中文日本") {
		t.Fatalf("overlay moved columns or split glyphs: %q", got)
	}
	if strings.Join(original, "\n") != strings.Join(v.previous, "\n") {
		t.Fatal("overlay modified original viewport")
	}
	out.Reset()
	v.RestoreRegion(2, 2, 6, 1)
	if !strings.Contains(out.String(), "中文日本語中文日本") || strings.Contains(out.String(), "\x1b[2K") {
		t.Fatalf("restore lost full glyphs: %q", out.String())
	}
}
