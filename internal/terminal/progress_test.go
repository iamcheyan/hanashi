package terminal

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestProgressResumesAndFitsNarrowTerminals(t *testing.T) {
	now := time.Now()
	p := Progress{label: "下载模型层", baseline: 2 << 20, done: 4 << 20, total: 8 << 20, started: now.Add(-2 * time.Second)}
	wide := p.line(90, now)
	for _, want := range []string{"50%", "4.0 MiB / 8.0 MiB", "1.0 MiB/s", "~4s"} {
		if !strings.Contains(wide, want) {
			t.Errorf("%q missing from %q", want, wide)
		}
	}
	for _, width := range []int{0, 8, 20, 40, 60, 90} {
		if got := ansi.StringWidth(p.line(width, now)); got > width {
			t.Errorf("line width %d exceeds %d", got, width)
		}
	}
}

func TestProgressLogsMilestonesWithoutTerminalCodes(t *testing.T) {
	var out bytes.Buffer
	p := NewProgress(&out, "Checking")
	for n := range int64(101) {
		p.Set("Download", n, 100)
	}
	p.Set("Verifying", 0, 0)
	p.Close()
	p.Set("Late event", 0, 0)
	log := out.String()
	if strings.Count(log, "Download") != 5 || !strings.Contains(log, "100%") || strings.ContainsAny(log, "\r\x1b") || !strings.HasSuffix(log, "Verifying\n") {
		t.Fatalf("unexpected progress log %q", log)
	}
}
