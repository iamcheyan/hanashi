package main

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
)

const (
	clearPreview    = "\r\x1b[2K"
	previewInterval = 50 * time.Millisecond
	spinnerInterval = 120 * time.Millisecond
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Reparse the accumulated Markdown so newly completed tables and fences can
// change how earlier text looks. Only a screenful is repainted; the final
// render writes the whole reply to normal terminal scrollback.
type replyPreview struct {
	out       io.Writer
	size      func() (int, int)
	render    func(string) string
	text      strings.Builder
	last      time.Time
	rows      int
	color     bool
	immediate bool
	paint     func([]string)
}

// showSpinner updates a single status line until the first response chunk
// arrives. It returns a function that stops and clears the line.
func (p *replyPreview) showSpinner(label string) func() {
	return p.showSpinnerStyle(label, false)
}

// showXerjSpinner uses the same line as showSpinner and paints it magenta
// so an index build or a local XERJ call is distinct from ordinary tools.
func (p *replyPreview) showXerjSpinner(label string) func() {
	return p.showSpinnerStyle(label, true)
}

func (p *replyPreview) showSpinnerStyle(label string, xerj bool) func() {
	if p.out == nil {
		return func() {}
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(done)
		ticker := time.NewTicker(spinnerInterval)
		defer ticker.Stop()
		frame := 0
		write := func() {
			status := label
			if p.immediate {
				if elapsed := time.Since(started); elapsed >= 500*time.Millisecond {
					status = fmt.Sprintf("%s · %.1fs", label, elapsed.Seconds())
				}
			}
			glyph := spinnerFrames[frame%len(spinnerFrames)]
			text := glyph + " " + status
			if p.size != nil {
				width, _ := p.size()
				text = ansi.Truncate(text, max(0, width-1), "")
			}
			if text == "" {
				return
			}
			pal := theme.Current()
			switch {
			case p.color && (xerj || p.immediate):
				fmt.Fprintf(p.out, "\r\x1b[2K\x1b["+pal.ToolAccent+"m%s\x1b[0m\x1b["+pal.Muted+"m%s\x1b[39m", glyph, strings.TrimPrefix(text, glyph))
			case p.color:
				fmt.Fprintf(p.out, "\r\x1b[2K\x1b["+pal.Muted+"m%s\x1b[39m", text)
			default:
				fmt.Fprint(p.out, clearPreview, text)
			}
			frame++
		}
		if p.immediate {
			write()
		}
		for {
			select {
			case <-ticker.C:
				write()
			case <-stop:
				if frame > 0 {
					fmt.Fprint(p.out, clearPreview)
				}
				return
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stop)
		<-done
	})
}

func (p *replyPreview) feed(chunk string) {
	if chunk == "" {
		return
	}
	p.text.WriteString(chunk)
	now := time.Now()
	if now.Sub(p.last) < previewInterval {
		return
	}
	width, height := 80, 24
	if p.size != nil {
		width, height = p.size()
	}
	source := tailPreviewText(p.text.String(), width, height)
	if p.paint != nil {
		source = p.text.String()
	}
	rows := previewRows(p.render(source), width, height)
	if p.paint != nil {
		rows = previewRows(p.render(source), width, max(height, len(source)+1))
	}
	if p.paint != nil {
		p.paint(rows)
		p.rows, p.last = len(rows), now
		return
	}
	// Never repaint multiple terminal rows while streaming. User scrolling,
	// resize, spinner or tool output can invalidate the cached cursor origin;
	// a multi-row diff then leaks partial/duplicate preview into scrollback.
	// The complete Markdown is rendered once after the turn finishes.
	if p.immediate && len(rows) > 1 {
		rows = rows[len(rows)-1:]
	}
	if p.rows == 0 && len(rows) == 0 {
		return
	}
	reset := ""
	if p.color {
		reset = "\x1b[0m"
	}
	var frame strings.Builder
	// Keep preview rows on one physical line even if the terminal measures
	// ambiguous-width characters differently from the renderer.
	frame.WriteString("\x1b[?7l")
	if p.rows > 1 {
		fmt.Fprintf(&frame, "\x1b[%dA", p.rows-1)
	}
	lineCount := max(p.rows, len(rows))
	for i := 0; i < lineCount; i++ {
		if i > 0 {
			frame.WriteString("\r\n")
		}
		frame.WriteString("\r\x1b[2K")
		if i < len(rows) {
			frame.WriteString(rows[i])
		}
	}
	if up := lineCount - max(1, len(rows)); up > 0 {
		fmt.Fprintf(&frame, "\x1b[%dA", up)
	}
	frame.WriteString(reset)
	frame.WriteString("\x1b[?7h")
	fmt.Fprint(p.out, frame.String())
	p.rows, p.last = len(rows), now
}

func (p *replyPreview) clear() {
	if p.paint != nil {
		if p.rows > 0 {
			p.paint(nil)
		}
		p.rows = 0
		return
	}
	var frame strings.Builder
	for row := p.rows; row > 0; row-- {
		frame.WriteString(clearPreview)
		if row > 1 {
			frame.WriteString("\x1b[1A")
		}
	}
	if p.rows > 0 {
		io.WriteString(p.out, frame.String())
	}
	p.rows = 0
}

func (p *replyPreview) reset() {
	p.clear()
	p.text.Reset()
	p.last = time.Time{}
}

// tailPreviewText bounds live streaming Markdown parsing to the trailing
// screenfuls so very long replies stay <1ms per frame without stutter.
func tailPreviewText(s string, width, height int) string {
	budget := max(3072, width*height*3)
	if len(s) <= budget {
		return s
	}
	cut := len(s) - budget
	// Move forward to a clean newline boundary (and valid UTF-8 boundary).
	if nl := strings.IndexByte(s[cut:], '\n'); nl >= 0 {
		cut += nl + 1
	}
	if cut >= len(s) {
		return s
	}
	prefix := s[:cut]
	tail := s[cut:]
	// If the cut lands inside an open fenced code block, reopen it for preview.
	if strings.Count(prefix, "```")%2 == 1 {
		return "```\n" + tail
	}
	return tail
}

func previewRows(text string, width, height int) []string {
	// Leave a spare row and column so the cursor never wraps implicitly.
	if width < 3 || height < 2 || strings.TrimSpace(ansi.Strip(text)) == "" {
		return nil
	}
	text = strings.Trim(text, "\n")
	text = strings.ReplaceAll(text, "\t", "    ")
	rows := strings.Split(ansi.Hardwrap(text, width-1, true), "\n")
	return rows[max(0, len(rows)-height+1):]
}

var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// Keep renderer colors and styling, but discard other terminal controls that
// could appear after Markdown entity decoding (e.g. an encoded ESC or BEL).
func safeMarkdownOutput(text string) string {
	var result strings.Builder
	start := 0
	for _, loc := range sgr.FindAllStringIndex(text, -1) {
		result.WriteString(clean(text[start:loc[0]]))
		result.WriteString(text[loc[0]:loc[1]])
		start = loc[1]
	}
	result.WriteString(clean(text[start:]))
	return result.String()
}
