package terminal

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/iamcheyan/hoshi/internal/theme"
)

// FullScreen owns an nvim-style full-window interface: the alternate screen,
// a background-filled surface, one header row, a scrolling body, the composer
// area and the pinned status bar. Rendering stays line based; callers keep
// writing ordinary text and the region writer keeps it inside the body.
type FullScreen struct {
	Out    io.Writer
	active bool
	width  int
	height int
	// Header returns one styled row for the top of the screen.
	Header func(width int) string
}

// Enter switches to the alternate screen filled with the theme background.
// It is safe to call once; Leave restores the terminal.
func (f *FullScreen) Enter() error {
	if f == nil || f.Out == nil || f.active {
		return nil
	}
	bg := themeBackground()
	var b strings.Builder
	// SGR mouse reporting lets the editor receive wheel events instead of
	// leaving them to the terminal emulator's scrollback.
	b.WriteString("\x1b[?25l\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h")
	if bg != "" {
		b.WriteString(bg)
	}
	b.WriteString("\x1b[2J\x1b[H")
	if bg != "" {
		b.WriteString("\x1b[0m")
	}
	if _, err := io.WriteString(f.Out, b.String()); err != nil {
		return err
	}
	f.active = true
	return nil
}

// Leave restores the primary screen and the default colors.
func (f *FullScreen) Leave() error {
	if f == nil || f.Out == nil || !f.active {
		return nil
	}
	f.active = false
	_, err := io.WriteString(f.Out, "\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[0m\x1b[r\x1b[?1049l\x1b[0 q\x1b[?25h")
	return err
}

// Active reports whether the alternate screen is in use.
func (f *FullScreen) Active() bool { return f != nil && f.active }

// PaintBackground refills the whole screen with the theme background. It runs
// after entering and on resize, before any text is drawn again.
func (f *FullScreen) PaintBackground() error {
	if !f.Active() {
		return nil
	}
	bg := themeBackground()
	var b strings.Builder
	b.WriteString("\x1b[0m")
	if bg == "" {
		b.WriteString("\x1b[2J")
	} else {
		b.WriteString(bg + "\x1b[2J\x1b[0m")
	}
	_, err := io.WriteString(f.Out, b.String())
	return err
}

// DrawHeader paints the top row. Called after every resize.
func (f *FullScreen) DrawHeader(width int) {
	if !f.Active() || f.Header == nil || width < 1 {
		return
	}
	line, _, _ := strings.Cut(f.Header(width), "\n")
	_, _ = fmt.Fprintf(f.Out, "\x1b[1;1H\x1b[2K%s", padRow(line, width))
}

// BackgroundWriter decorates a writer so every printed cell keeps the theme
// background: resets re-apply it, and rows pad with it to the full width.
func (f *FullScreen) BackgroundWriter(w io.Writer) io.Writer {
	if f == nil {
		return w
	}
	return &backgroundWriter{w: w, bg: themeBackground(), dynamic: true}
}

type backgroundWriter struct {
	w       io.Writer
	bg      string
	dynamic bool
}

func (b *backgroundWriter) Write(p []byte) (int, error) {
	if b.dynamic {
		b.bg = themeBackground()
	}
	if b.bg == "" || len(p) == 0 {
		return b.w.Write(p)
	}
	out := make([]byte, 0, len(p)+len(b.bg)*2)
	out = append(out, b.bg...)
	for i := 0; i < len(p); {
		// A full reset clears the background for any cell printed afterwards,
		// so re-arm it right after the complete "\x1b[0m" sequence.
		if bytes.HasPrefix(p[i:], []byte("\x1b[0m")) {
			out = append(out, "\x1b[0m"...)
			out = append(out, b.bg...)
			i += 4
			continue
		}
		out = append(out, p[i])
		i++
	}
	_, err := b.w.Write(out)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// RegionWriter prints body text inside the scrolling region instead of at the
// composer. It repositions to the last body row on demand so output always
// lands above the composer.
type RegionWriter struct {
	w      io.Writer
	row    func() int
	resync bool
	closed bool
}

// NewRegionWriter wraps w; row reports the last body row each time it is asked.
func NewRegionWriter(w io.Writer, row func() int) *RegionWriter {
	return &RegionWriter{w: w, row: row, resync: true}
}

// Resync marks the cursor as possibly outside the body, for example after the
// composer was repainted.
func (r *RegionWriter) Resync() {
	if r != nil {
		r.resync = true
	}
}

func (r *RegionWriter) Write(p []byte) (int, error) {
	if r.resync && len(p) > 0 {
		if row := r.row(); row > 0 {
			if _, err := fmt.Fprintf(r.w, "\x1b[%d;1H", row); err != nil {
				return 0, err
			}
		}
		r.resync = false
	}
	return r.w.Write(p)
}

func themeBackground() string { return themeBackgroundSeq() }

// padRow fills a row with its background to the terminal width.
func padRow(line string, width int) string {
	highlight := themeBackground()
	if highlight == "" {
		return line + "\x1b[0m"
	}
	line = strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+highlight)
	if pad := width - visibleWidth(line); pad > 0 {
		line += strings.Repeat(" ", pad)
	}
	return highlight + line + "\x1b[0m"
}

func themeBackgroundSeq() string {
	pal := theme.Current()
	if bg := pal.Background; bg != "" {
		if pal.Foreground != "" {
			bg = pal.Foreground + ";" + bg
		}
		return "\x1b[" + bg + "m"
	}
	return ""
}
