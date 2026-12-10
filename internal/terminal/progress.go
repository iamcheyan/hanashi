package terminal

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// Progress displays one transient terminal line or sparse plain-text output.
// Call Close before writing anything else to the same output.
type Progress struct {
	mu                    sync.Mutex
	out                   io.Writer
	fd                    int
	label                 string
	done, total, baseline int64
	started               time.Time
	frame, logged         int
	closed                bool
	stop, finished        chan struct{}
	observe               func(label string, done, total int64)
}

func NewProgress(out io.Writer, label string) *Progress {
	return NewProgressObserved(out, label, nil)
}

// NewProgressObserved reports progress updates to an optional observer.
func NewProgressObserved(out io.Writer, label string, observe func(string, int64, int64)) *Progress {
	p := &Progress{out: out, fd: -1, logged: -1, stop: make(chan struct{}), finished: make(chan struct{})}
	p.observe = observe
	if f, ok := out.(*os.File); ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" {
		p.fd = int(f.Fd())
	}
	p.Set(label, 0, 0)
	if p.fd < 0 {
		close(p.finished)
		return p
	}
	go func() {
		defer close(p.finished)
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-ticker.C:
				p.mu.Lock()
				if !p.closed {
					p.render()
				}
				p.mu.Unlock()
			}
		}
	}()
	return p
}

// Set reports byte counts for the current transfer, or total == 0 for an
// indeterminate phase. A transfer may begin at a partially downloaded offset.
func (p *Progress) Set(label string, done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	label = singleLine(ansi.Strip(label))
	total = max(0, total)
	done = min(max(0, done), total)
	changed := p.label != label || p.total != total || done < p.done
	if changed {
		p.started, p.baseline, p.logged = time.Now(), done, -1
	}
	p.label, p.done, p.total = label, done, total
	if p.observe != nil {
		p.observe(label, done, total)
	}
	if p.fd >= 0 {
		if changed || total > 0 && done == total && p.logged != 4 {
			p.render()
			if total > 0 && done == total {
				p.logged = 4
			}
		}
		return
	}
	bucket := 0
	line := label
	if total > 0 {
		ratio := float64(done) / float64(total)
		bucket = int(4 * ratio)
		line += fmt.Sprintf(" · %d%% · %s / %s", int(100*ratio), progressBytes(done), progressBytes(total))
	}
	if p.out != nil && bucket != p.logged {
		fmt.Fprintln(p.out, line)
		p.logged = bucket
	}
}

func (p *Progress) render() {
	width, _, err := term.GetSize(p.fd)
	if err != nil || width < 1 {
		width = 80
	}
	fmt.Fprintf(p.out, "\r\x1b[2K\x1b[?7l%s\x1b[?7h", p.line(width-1, time.Now()))
	p.frame++
}

func (p *Progress) line(width int, now time.Time) string {
	elapsed := now.Sub(p.started)
	if p.total == 0 {
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		return ansi.Truncate(fmt.Sprintf("%s %s · %s", frames[p.frame%len(frames)], p.label, elapsed.Round(time.Second)), width, "")
	}
	ratio := float64(p.done) / float64(p.total)
	percent := fmt.Sprintf("%3d%%", int(100*ratio))
	detail := fmt.Sprintf("%s / %s", progressBytes(p.done), progressBytes(p.total))
	if elapsed >= time.Second && p.done > p.baseline && p.done < p.total {
		speed := float64(p.done-p.baseline) / elapsed.Seconds()
		extra := " · " + progressBytes(int64(speed)) + "/s"
		if remaining := float64(p.total-p.done) / speed; remaining < (100 * time.Hour).Seconds() {
			extra += " · ~" + (time.Duration(remaining * float64(time.Second))).Round(time.Second).String()
		}
		if ansi.StringWidth(percent+" "+detail+extra)+12 <= width {
			detail += extra
		}
	}
	available := width - ansi.StringWidth(percent+" "+detail) - 4
	barWidth := min(20, available)
	if available >= 17 {
		barWidth = max(6, min(barWidth, available-min(20, ansi.StringWidth(p.label))-3))
	}
	if barWidth < 6 {
		return ansi.Truncate(percent+" "+p.label, width, "")
	}
	filled := int(ratio * float64(barWidth))
	bar := strings.Repeat("━", filled) + strings.Repeat("─", barWidth-filled)
	prefix := "[" + bar + "] " + percent + " "
	if available := width - ansi.StringWidth(prefix+detail) - 3; available >= 8 {
		return prefix + ansi.Truncate(p.label, available, "…") + " · " + detail
	}
	return prefix + detail
}

func (p *Progress) Close() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.stop)
		if p.fd >= 0 {
			fmt.Fprint(p.out, "\r\x1b[2K")
		}
	}
	p.mu.Unlock()
	<-p.finished
}

func progressBytes(n int64) string {
	value := float64(n)
	units := [...]string{"B", "KiB", "MiB", "GiB", "TiB"}
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}
