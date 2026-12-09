package terminal

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// Select presents a keyboard-driven list using the same input buffer as Read.
// Up/Down or Ctrl-P/Ctrl-N moves (wrapping at ends), typing filters options,
// Backspace edits the filter, Enter accepts, Esc clears filter or cancels,
// and Ctrl-C/Ctrl-D cancels. The rendered menu is erased cleanly on exit.
func (e *Editor) Select(title string, options []string, initial ...int) (int, error) {
	in, out := e.in, e.out
	if in == nil {
		return -1, errors.New("interactive selection requires a terminal")
	}
	if len(options) == 0 {
		return -1, errors.New("no choices available")
	}
	fd := int(in.Fd())
	if !term.IsTerminal(fd) {
		return -1, errors.New("interactive selection requires a terminal")
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return -1, err
	}
	defer term.Restore(fd, state)
	e.input.fd = fd
	e.input.alt = false

	initialIdx := 0
	if len(initial) != 0 {
		initialIdx = min(max(initial[0], 0), len(options)-1)
	}
	width, height, err := term.GetSize(fd)
	if err != nil || width < 8 || height < 5 {
		width, height = 80, 24
	}
	availHeight := height
	if e.anchor.active && e.anchor.lines > 0 && availHeight > e.anchor.lines+3 {
		availHeight -= e.anchor.lines
	}
	maxVisible := min(len(options), min(10, max(1, availHeight-3)))

	query := ""
	filtered := filterOptionIndices(options, "")
	selected := initialIdx
	start := 0
	renderedLines := 0

	clearMenu := func() {
		if renderedLines <= 0 {
			return
		}
		var b strings.Builder
		for i := 0; i < renderedLines; i++ {
			b.WriteString("\x1b[1A\r\x1b[2K")
		}
		_, _ = io.WriteString(out, b.String())
		renderedLines = 0
	}

	draw := func() error {
		var frame strings.Builder
		if renderedLines > 0 {
			fmt.Fprintf(&frame, "\x1b[%dA", renderedLines)
		}
		header := title
		if query != "" {
			header = fmt.Sprintf("%s  /%s (%d/%d)", title, query, len(filtered), len(options))
		} else if len(options) > maxVisible {
			header = fmt.Sprintf("%s  (%d/%d)", title, selected+1, len(options))
		}
		header = truncatePlain(singleLine(header), max(1, width-2))
		if e.Color {
			fmt.Fprintf(&frame, "\r\x1b[2K\x1b[90m%s\x1b[39m\r\n", header)
		} else {
			fmt.Fprintf(&frame, "\r\x1b[2K%s\r\n", header)
		}
		lines := 1

		rowMaxWidth := max(4, width-5)
		if len(filtered) == 0 {
			msg := truncatePlain("(no matches)", rowMaxWidth)
			if e.Color {
				fmt.Fprintf(&frame, "\r\x1b[2K   \x1b[90m%s\x1b[39m\r\n", msg)
			} else {
				fmt.Fprintf(&frame, "\r\x1b[2K   %s\r\n", msg)
			}
			lines++
		} else {
			if selected >= len(filtered) {
				selected = len(filtered) - 1
			}
			if selected < 0 {
				selected = 0
			}
			visible := min(len(filtered), maxVisible)
			start = min(max(start, selected-visible+1), selected)
			if start+visible > len(filtered) {
				start = max(0, len(filtered)-visible)
			}
			barWidth := min(max(12, width-2), 72)
			for i := start; i < start+visible; i++ {
				raw := singleLine(options[filtered[i]])
				text := ansi.Truncate(raw, rowMaxWidth, "…")
				if i == selected {
					if e.Color {
						pad := max(0, barWidth-3-visibleWidth(text))
						fmt.Fprintf(&frame, "\r\x1b[2K\x1b[48;5;60;1;97m ❯ %s%s \x1b[0m\r\n", text, strings.Repeat(" ", pad))
					} else {
						fmt.Fprintf(&frame, "\r\x1b[2K ❯ %s\r\n", text)
					}
				} else {
					if e.Color {
						if head, tail, ok := splitOptionLabel(text); ok {
							fmt.Fprintf(&frame, "\r\x1b[2K   %s\x1b[90m%s\x1b[39m\r\n", head, tail)
						} else {
							fmt.Fprintf(&frame, "\r\x1b[2K   %s\r\n", text)
						}
					} else {
						fmt.Fprintf(&frame, "\r\x1b[2K   %s\r\n", text)
					}
				}
				lines++
			}
		}
		// Erase any leftover rows when filtering shrinks the list.
		extra := renderedLines - lines
		for i := 0; i < extra; i++ {
			frame.WriteString("\r\x1b[2K\r\n")
		}
		if extra > 0 {
			fmt.Fprintf(&frame, "\x1b[%dA", extra)
		}
		renderedLines = lines
		_, err := io.WriteString(out, frame.String())
		return err
	}

	if err := draw(); err != nil {
		return -1, err
	}
	for {
		k, text, err := e.input.next()
		if err != nil {
			clearMenu()
			return -1, err
		}
		switch k {
		case keyUp, 16:
			if len(filtered) > 0 {
				if selected > 0 {
					selected--
				} else {
					selected = len(filtered) - 1
				}
			}
			if err := draw(); err != nil {
				clearMenu()
				return -1, err
			}
		case keyDown, 14:
			if len(filtered) > 0 {
				if selected+1 < len(filtered) {
					selected++
				} else {
					selected = 0
				}
			}
			if err := draw(); err != nil {
				clearMenu()
				return -1, err
			}
		case '\r', '\n':
			if len(filtered) == 0 {
				continue
			}
			choice := filtered[selected]
			clearMenu()
			return choice, nil
		case 0x1b:
			if query != "" {
				query = ""
				filtered = filterOptionIndices(options, "")
				selected = 0
				start = 0
				if err := draw(); err != nil {
					clearMenu()
					return -1, err
				}
				continue
			}
			clearMenu()
			return -1, errors.New("selection canceled")
		case 3, 4:
			clearMenu()
			return -1, errors.New("selection canceled")
		case 8, 127:
			if query != "" {
				_, size := utf8.DecodeLastRuneInString(query)
				query = query[:len(query)-size]
				filtered = filterOptionIndices(options, query)
				selected = 0
				start = 0
				if err := draw(); err != nil {
					clearMenu()
					return -1, err
				}
			}
		case keyText:
			if text != "" {
				query += text
				filtered = filterOptionIndices(options, query)
				selected = 0
				start = 0
				if err := draw(); err != nil {
					clearMenu()
					return -1, err
				}
			}
		}
	}
}

func splitOptionLabel(text string) (head, tail string, ok bool) {
	if idx := strings.Index(text, " · "); idx > 0 {
		return text[:idx], text[idx:], true
	}
	if idx := strings.Index(text, "  "); idx > 0 {
		return text[:idx], text[idx:], true
	}
	return "", "", false
}

func filterOptionIndices(options []string, query string) []int {
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	indices := make([]int, 0, len(options))
	if len(tokens) == 0 {
		for i := range options {
			indices = append(indices, i)
		}
		return indices
	}
	for i, opt := range options {
		lower := strings.ToLower(opt)
		matched := true
		for _, tok := range tokens {
			if !strings.Contains(lower, tok) {
				matched = false
				break
			}
		}
		if matched {
			indices = append(indices, i)
		}
	}
	return indices
}
