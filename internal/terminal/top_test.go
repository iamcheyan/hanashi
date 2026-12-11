package terminal

import (
	"bytes"
	"strings"
	"testing"
)

func TestTopDoesNotReserveBlankScrollRows(t *testing.T) {
	var out bytes.Buffer
	a := bottomAnchor{}
	s := screen{out: &out, anchor: &a, bottom: func(int) []string { return []string{"footer"} }, top: func(int) []string { return []string{"notice"} }}
	if got := s.reserve(20, 10); got != 9 {
		t.Fatalf("pane height = %d", got)
	}
	if a.topLines != 0 || !strings.Contains(out.String(), "\x1b[1;9r") || strings.Contains(out.String(), "\x1b[4;9r") {
		t.Fatalf("top notice changed scroll region: %q, %+v", out.String(), a)
	}
}

func TestTopOverlayUsesOnlyUpperRightCells(t *testing.T) {
	var frame strings.Builder
	appendTopOverlay(&frame, []string{"notify"}, 40, 12)
	got := frame.String()
	if !strings.Contains(got, "\x1b[1;33H") || !strings.Contains(got, "notify") || strings.Contains(got, "\x1b[1;1H") {
		t.Fatalf("notification is not a right-aligned overlay: %q", got)
	}
}

func TestTopSmallHeightAndSanitization(t *testing.T) {
	for _, tc := range []struct{ height, top, pane int }{{1, 0, 1}, {2, 0, 2}, {3, 0, 3}, {4, 0, 4}, {8, 0, 8}} {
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
