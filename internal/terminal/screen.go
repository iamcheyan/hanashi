package terminal

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
	"golang.org/x/term"
)

// PromptPrefix and ChatIndent share the same terminal width so that the
// prompt, generation status, and reply have a common text column.
const (
	PromptPrefix = "❯ "
	ChatIndent   = "  "
	prompt       = PromptPrefix
)

type screen struct {
	out         io.Writer
	fd          int
	rows        int
	row         int
	bottom      func(int) []string
	top         func(int) []string
	anchor      *bottomAnchor
	color       bool
	placeholder string
	suggestions []Completion
	selected    int
	menuRows    int
}

// bottomAnchor remembers the scroll region so the footer stays under the transcript.
type bottomAnchor struct {
	width, height, lines, topLines int
	active                         bool
}

func terminalSize(fd int) (width, height int) {
	width, height, err := term.GetSize(fd)
	if err != nil || width < 1 || height < 1 {
		return 80, 24
	}
	return width, height
}

func (s *screen) reserveSize() {
	width, height := terminalSize(s.fd)
	s.reserve(width, height)
}

func (s *screen) redraw(lead string, cells []cell, cursor int, label func(cell) string) error {
	width, height := terminalSize(s.fd)
	height = s.reserve(width, height)
	rows, row, col := layout(lead, cells, cursor, width, label)
	// Keep the editing cursor visible when the draft exceeds a pane's height.
	menuHeight := min(5, min(len(s.suggestions), max(0, height-len(rows))))
	editorHeight := max(1, height-menuHeight)
	start := max(0, row-editorHeight+1)
	rows, row = rows[start:min(start+editorHeight, len(rows))], row-start
	menuStart := max(0, s.selected-menuHeight+1)
	for i := menuStart; i < menuStart+menuHeight; i++ {
		prefix := "  "
		if i == s.selected {
			prefix = "→ "
		}
		line := truncatePlain(prefix+singleLine(s.suggestions[i].Label), max(1, width-1))
		if s.color && i == s.selected {
			line = "\x1b[36m" + line + "\x1b[39m"
		}
		rows = append(rows, line)
	}
	var b strings.Builder
	b.WriteByte('\r')
	moveUp(&b, min(s.row, height-1))
	for i := range max(len(rows), min(s.rows, height)) {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString("\x1b[2K")
		if i < len(rows) {
			line := rows[i]
			if i == 0 && start == 0 && s.color && lead == prompt && strings.HasPrefix(line, prompt) {
				line = "\x1b[1;35m" + prompt + "\x1b[0m" + line[len(prompt):]
			}
			b.WriteString(line)
			if i == 0 && start == 0 && len(cells) == 0 && lead == prompt && s.placeholder != "" && width > 4 {
				ph := truncatePlain(s.placeholder, width-3)
				if s.color {
					b.WriteString("\x1b[90m" + ph + "\x1b[39m")
				} else {
					b.WriteString(ph)
				}
			}
		}
	}
	moveUp(&b, max(len(rows), min(s.rows, height))-1-row)
	b.WriteByte('\r')
	if col > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", col)
	}
	_, err := io.WriteString(s.out, b.String())
	s.rows, s.row, s.menuRows = len(rows), row, menuHeight
	return err
}

// reserve pins up to three header rows and the footer around the scroll pane.
// Reserve the same number of header rows even when the callback is temporarily
// empty, so asynchronous notification changes never move the editing cursor.
func (s *screen) reserve(width, height int) int {
	if s.anchor == nil || height < 1 || width < 1 {
		return height
	}
	var footer []string
	if s.bottom != nil {
		footer = s.bottom(width)
	}
	n := len(footer)
	if n > height-2 {
		n, footer = 0, nil
	}
	t := 0
	if n == 0 {
		if s.anchor.active {
			_, _ = io.WriteString(s.out, "\x1b[r")
			s.anchor.active = false
		}
		return height
	}
	changed := !s.anchor.active || s.anchor.width != width || s.anchor.height != height || s.anchor.lines != n || s.anchor.topLines != t
	var b strings.Builder
	if changed {
		fmt.Fprintf(&b, "\x1b[%d;%dr\x1b[%d;1H", t+1, height-n, height-n)
		s.rows, s.row = 0, 0
		s.anchor.width, s.anchor.height, s.anchor.lines, s.anchor.topLines = width, height, n, t
		s.anchor.active = true
	} else {
		b.WriteString("\x1b7")
	}
	for i, line := range footer {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", height-n+1+i, line)
	}
	if changed {
		fmt.Fprintf(&b, "\x1b[%d;1H", height-n)
	} else {
		b.WriteString("\x1b8")
	}
	_, _ = io.WriteString(s.out, b.String())
	return height - n - t
}

// A notification is data, not terminal control. Strip escape/control bytes
// before truncating to avoid writing into the scroll pane or wrapping rows.
func safeTopLine(line string, width int) string {
	return truncatePlain(singleLine(stripTerminalControls(line)), max(0, width-1))
}

func appendTopOverlay(frame *strings.Builder, lines []string, width, height int) {
	for i, raw := range lines {
		row := i + 1
		if row > height {
			break
		}
		text := " " + safeTopLine(raw, max(0, width-2)) + " "
		column := max(1, width-visibleWidth(text)+1)
		fmt.Fprintf(frame, "\x1b[%d;%dH\x1b[48;2;48;64;52m\x1b[38;2;230;236;230m%s\x1b[0m", row, column, text)
	}
}

func stripTerminalControls(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] == '\x1b' {
			i++
			if i < len(line) && line[i] == '[' {
				i++
				for i < len(line) && (line[i] < '@' || line[i] > '~') {
					i++
				}
				if i < len(line) {
					i++
				}
			} else if i < len(line) {
				i++
			}
			continue
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

func (s *screen) clear() error {
	if s.rows == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteByte('\r')
	moveUp(&b, s.row)
	for i := range s.rows {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString("\x1b[2K")
	}
	moveUp(&b, s.rows-1)
	s.rows, s.row, s.menuRows = 0, 0, 0
	_, err := io.WriteString(s.out, b.String())
	return err
}

// submit replaces the folded draft with its full text in the terminal transcript.
func (s *screen) submit(cells []cell, label func(cell) string, interactive bool) error {
	if interactive {
		hasPaste := slices.ContainsFunc(cells, func(c cell) bool { return c.Paste != nil })
		if !hasPaste && !(len(cells) == 0 && s.placeholder != "") {
			return s.finish()
		}
		if err := s.clear(); err != nil {
			return err
		}
	}

	var b strings.Builder
	if interactive {
		if s.color {
			b.WriteString("\x1b[1;35m" + prompt + "\x1b[0m")
		} else {
			b.WriteString(prompt)
		}
	}
	for _, c := range cells {
		switch {
		case c.File != nil:
			b.WriteString(label(c))
		case c.Paste != nil:
			b.WriteString(*c.Paste)
		case c.Image != nil:
			b.WriteString(label(c))
		default:
			b.WriteString(c.Text)
		}
	}
	b.WriteByte('\n')
	output := b.String()
	if interactive {
		output = strings.ReplaceAll(output, "\n", "\r\n")
	}
	_, err := io.WriteString(s.out, output)
	return err
}

func (s *screen) finish() error {
	var b strings.Builder
	if down := s.rows - s.row - 1; down > 0 {
		fmt.Fprintf(&b, "\x1b[%dB", down)
	}
	for range s.menuRows {
		b.WriteString("\r\x1b[2K\x1b[1A")
	}
	b.WriteString("\r\n")
	s.rows, s.row, s.menuRows = 0, 0, 0
	_, err := io.WriteString(s.out, b.String())
	return err
}

func moveUp(w io.Writer, count int) {
	if count > 0 {
		fmt.Fprintf(w, "\x1b[%dA", count)
	}
}

func layout(lead string, cells []cell, cursor, width int, label func(cell) string) (rows []string, row, col int) {
	var line strings.Builder
	x := 0
	newline := func() {
		rows = append(rows, line.String())
		line.Reset()
		x = 0
	}
	write := func(text string) {
		g := uniseg.NewGraphemes(text)
		for g.Next() {
			str, w := g.Str(), g.Width()
			switch str {
			case "\n":
				newline()
				continue
			case "\t":
				w = min(width, 4-x%4)
				str = strings.Repeat(" ", w)
			}
			if w > width {
				str, w = "?", 1
			}
			if x+w > width {
				newline()
			}
			line.WriteString(str)
			x += w
		}
	}
	write(lead)
	for i := 0; i <= len(cells); i++ {
		if i == cursor {
			if x == width && (i == len(cells) || cells[i].Text != "\n") {
				newline()
			}
			row, col = len(rows), min(x, width-1)
		}
		if i == len(cells) {
			break
		}
		c := cells[i]
		if !c.atomic() {
			write(c.Text)
		} else {
			write(label(c))
		}
	}
	return append(rows, line.String()), row, col
}

func singleLine(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		default:
			return r
		}
	}, text)
}
