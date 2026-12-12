package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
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
