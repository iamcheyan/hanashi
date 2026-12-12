package terminal

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
	"golang.org/x/term"
)

func toggleChecklistItem(selected []bool, index int) {
	if index >= 0 && index < len(selected) {
		selected[index] = !selected[index]
	}
}

// Checklist presents a multi-select list. Space toggles an item; Enter applies
// the selection; Escape cancels and returns the original selection.
func (e *Editor) Checklist(title string, options []string, selected []bool) ([]bool, error) {
	if e.in == nil || !term.IsTerminal(int(e.in.Fd())) {
		return nil, errors.New("interactive checklist requires a terminal")
	}
	in, out := e.in, e.out
	fd := int(in.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer term.Restore(fd, state)
	result := make([]bool, len(options))
	copy(result, selected)
	width, height, err := term.GetSize(fd)
	if err != nil || width < 8 || height < 5 {
		width, height = 80, 24
	}
	e.PositionComposer()
	available := height
	if e.anchor.active {
		available = max(1, available-e.anchor.lines-e.anchor.topLines-e.anchor.composer)
	}
	visible := min(len(options), min(10, max(1, available-3)))
	cursor, start, rendered := 0, 0, 0
	clear := func() {
		for i := 0; i < rendered; i++ {
			_, _ = io.WriteString(out, "\x1b[1A\r\x1b[2K")
		}
		rendered = 0
	}
	draw := func() error {
		var b strings.Builder
		if rendered > 0 {
			fmt.Fprintf(&b, "\x1b[%dA", rendered)
		}
		fmt.Fprintf(&b, "\r\x1b[2K%s\r\n", ansi.Truncate(singleLine(title), width-2, "…"))
		lines := 1
		if len(options) == 0 {
			b.WriteString("\r\x1b[2K  (无插件)\r\n")
			lines++
		} else {
			start = min(max(start, cursor-visible+1), cursor)
			if start+visible > len(options) {
				start = max(0, len(options)-visible)
			}
			for i := start; i < min(len(options), start+visible); i++ {
				mark := "[ ]"
				if result[i] {
					mark = "[✓]"
				}
				prefix := "   "
				if i == cursor {
					prefix = " → "
				}
				text := ansi.Truncate(singleLine(options[i]), max(1, width-9), "…")
				line := prefix + mark + " " + text
				if e.Color && i == cursor {
					line = "\x1b[" + theme.Current().Info + "m" + line + "\x1b[39m"
				}
				fmt.Fprintf(&b, "\r\x1b[2K%s\r\n", line)
				lines++
			}
		}
		if rendered > lines {
			for i := rendered - lines; i > 0; i-- {
				b.WriteString("\r\x1b[2K\r\n")
			}
			fmt.Fprintf(&b, "\x1b[%dA", rendered-lines)
		}
		rendered = lines
		_, err := io.WriteString(out, b.String())
		return err
	}
	if err := draw(); err != nil {
		return nil, err
	}
	for {
		k, text, err := e.input.next()
		if err != nil {
			clear()
			return nil, err
		}
		switch k {
		case keyUp, 16:
			cursor = max(0, cursor-1)
		case keyDown, 14:
			cursor = min(max(0, len(options)-1), cursor+1)
		case keyText:
			if text == " " {
				toggleChecklistItem(result, cursor)
			}
		case '\r', '\n':
			clear()
			return result, nil
		case 0x1b, 3, 4:
			clear()
			return selected, nil
		}
		if err := draw(); err != nil {
			clear()
			return nil, err
		}
	}
}
