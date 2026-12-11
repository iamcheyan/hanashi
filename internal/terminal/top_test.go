package terminal

import (
	"bytes"
	"strings"
	"testing"
)

func TestTopReserveKeepsCursorAndFixedMargins(t *testing.T) {
	var out bytes.Buffer
	items := []string{"one"}
	a := bottomAnchor{}
	s := screen{out: &out, anchor: &a, bottom: func(int) []string { return []string{"footer"} }, top: func(int) []string { return items }}
	if got := s.reserve(20, 10); got != 6 {
		t.Fatalf("pane height = %d", got)
	}
	if !strings.Contains(out.String(), "\x1b[4;9r") || a.topLines != 3 {
		t.Fatalf("incorrect margins: %q, %+v", out.String(), a)
	}
	out.Reset()
	items = nil
	s.reserve(20, 10)
	if strings.Contains(out.String(), "\x1b[4;9r") || !strings.HasPrefix(out.String(), "\x1b7") || !strings.HasSuffix(out.String(), "\x1b8") {
		t.Fatalf("paint changed cursor/region: %q", out.String())
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(out.String(), "\x1b["+string(rune('0'+i))+";1H\x1b[2K") {
			t.Fatalf("top row %d not cleared: %q", i, out.String())
		}
	}
}

func TestTopSmallHeightAndSanitization(t *testing.T) {
	for _, tc := range []struct{ height, top, pane int }{{1, 0, 1}, {2, 0, 2}, {3, 1, 2}, {4, 2, 2}, {8, 3, 5}} {
		var out bytes.Buffer
		s := screen{out: &out, anchor: &bottomAnchor{}, top: func(int) []string { return []string{"notice"} }}
		if got := s.reserve(5, tc.height); got != tc.pane || s.anchor.topLines != tc.top {
			t.Errorf("height %d: pane=%d top=%d", tc.height, got, s.anchor.topLines)
		}
	}
	line := safeTopLine("a\x1b[2J\x1b[5;1H\n你好hello\r", 6)
	if strings.ContainsAny(line, "\x1b\n\r") || visibleWidth(line) > 5 || !strings.HasPrefix(line, "a") {
		t.Fatalf("unsafe top line: %q", line)
	}
}
