package terminal

import (
	"strings"
	"testing"
)

func TestRightHintFormatting(t *testing.T) {
	row := formatChoiceRow("[Pi] PI TEST · model\x005m", 80, true, false)
	if !strings.Contains(row, "[Pi] PI TEST") || !strings.HasSuffix(strings.TrimSpace(row), "5m") {
		t.Fatalf("right hint not at row end: %q", row)
	}
	if visibleWidth(row) > 75 {
		t.Fatalf("row exceeds width: %d %q", visibleWidth(row), row)
	}
}
