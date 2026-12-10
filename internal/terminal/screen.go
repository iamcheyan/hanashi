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

const (
	prompt    = "❯ "
	vimPrompt = "❮ "
)

type screen struct {
	out         io.Writer
	fd          int
	rows        int
	row         int
	bottom      func(int) []string
	anchor      *bottomAnchor
	color       bool
	placeholder string
	cursorStyle int
	suggestions []Completion
	selected    int
	menuRows    int
}

// bottomAnchor remembers the scroll region so the footer stays under the transcript.
type bottomAnchor struct {
	width, height, lines int
	active               bool
}

func terminalSize(fd int) (width, height int) {
	width, height, err := term.GetSize(fd)
	if err != nil || width < 1 || height < 1 {
		return 80, 24
	}
	return width, height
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
	if s.cursorStyle != 0 {
		fmt.Fprintf(&b, "\x1b[%d q", s.cursorStyle)
	}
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

// reserve pins footer lines to the bottom of the screen and keeps the editor
// inside the scroll region above them. Setting the region homes the cursor,
// so a size change also drops the remembered editor rows.
func (s *screen) reserve(width, height int) int {
	if s.bottom == nil || s.anchor == nil || height < 3 {
		return height
	}
	lines := s.bottom(width)
	n := len(lines)
	if n == 0 || height <= n+1 {
		if s.anchor.active {
			_, _ = io.WriteString(s.out, "\x1b[r")
			s.anchor.active = false
		}
		return height
	}
	resized := !s.anchor.active || s.anchor.width != width || s.anchor.height != height || s.anchor.lines != n
	if resized {
		fmt.Fprintf(s.out, "\x1b[1;%dr\x1b[%d;1H", height-n, height-n)
		s.rows, s.row = 0, 0
		s.anchor.width, s.anchor.height, s.anchor.lines = width, height, n
		s.anchor.active = true
	}
	var b strings.Builder
	if !resized {
		b.WriteString("\x1b7")
	}
	for i, line := range lines {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", height-n+1+i, line)
	}
	if resized {
		fmt.Fprintf(&b, "\x1b[%d;1H", height-n)
	} else {
		b.WriteString("\x1b8")
	}
	_, _ = io.WriteString(s.out, b.String())
	return height - n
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
	return layoutPositions(lead, cells, cursor, width, label, nil)
}

func layoutPositions(lead string, cells []cell, cursor, width int, label func(cell) string, visit func(int, int, int)) (rows []string, row, col int) {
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
		if i == cursor || visit != nil {
			cursorRow, cursorCol := len(rows), min(x, width-1)
			if x == width && (i == len(cells) || cells[i].Text != "\n") {
				cursorRow, cursorCol = len(rows)+1, 0
				if i == cursor {
					newline()
				}
			}
			if visit != nil {
				visit(i, cursorRow, cursorCol)
			}
			if i == cursor {
				row, col = cursorRow, cursorCol
			}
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
