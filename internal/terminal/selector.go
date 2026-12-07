package terminal

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// Select presents a small keyboard-driven list. Up/Down (or Ctrl-P/Ctrl-N)
// moves the cursor, Enter accepts, and Esc/Ctrl-C cancels.
func Select(in *os.File, out io.Writer, title string, options []string) (int, error) {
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
	inpt := input{r: bufio.NewReader(in), fd: fd}
	selected := 0
	width, height, err := term.GetSize(fd)
	if err != nil || width < 4 || height < 4 {
		width, height = 80, 24
	}
	visible := min(len(options), height-3)
	start := 0
	draw := func(redraw bool) error {
		start = min(max(start, selected-visible+1), selected)
		var frame strings.Builder
		if redraw {
			fmt.Fprintf(&frame, "\x1b[%dA", visible)
		}
		for i := start; i < start+visible; i++ {
			marker := "  "
			if i == selected {
				marker = "❯ "
			}
			fmt.Fprintf(&frame, "\r\x1b[2K%s%s\r\n", marker, ansi.Truncate(options[i], width-3, "…"))
		}
		_, err := io.WriteString(out, frame.String())
		return err
	}
	if _, err := fmt.Fprintf(out, "\r\n%s\r\n", ansi.Truncate(title, width-1, "…")); err != nil {
		return -1, err
	}
	if err := draw(false); err != nil {
		return -1, err
	}
	for {
		k, text, err := inpt.next()
		if err != nil {
			return -1, err
		}
		switch k {
		case keyUp, 16:
			if selected > 0 {
				selected--
			}
			if err := draw(true); err != nil {
				return -1, err
			}
		case keyDown, 14:
			if selected+1 < len(options) {
				selected++
			}
			if err := draw(true); err != nil {
				return -1, err
			}
		case '\r', '\n':
			fmt.Fprint(out, "\r\n")
			return selected, nil
		case 3, 0x1b:
			fmt.Fprint(out, "\r\n")
			return -1, errors.New("selection canceled")
		case keyText:
			if strings.EqualFold(text, "j") && selected+1 < len(options) {
				selected++
			}
			if strings.EqualFold(text, "k") && selected > 0 {
				selected--
			}
			if err := draw(true); err != nil {
				return -1, err
			}
		}
	}
}
