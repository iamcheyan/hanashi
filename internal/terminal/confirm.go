package terminal

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
	"golang.org/x/term"
)

// Confirm renders a centered floating approval card over the existing screen.
// It does not reserve composer rows or mutate the editor layout.
func (e *Editor) Confirm(label, prompt string) (allowed bool, err error) {
	if e == nil || e.in == nil || e.out == nil {
		return false, fmt.Errorf("confirmation requires an interactive terminal")
	}
	fd := int(e.in.Fd())
	if !term.IsTerminal(fd) {
		return false, fmt.Errorf("confirmation requires an interactive terminal")
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return false, err
	}
	defer term.Restore(fd, state)
	e.input.fd = fd
	e.input.alt = false
	e.input.discardPending()

	width, height, sizeErr := term.GetSize(fd)
	if sizeErr != nil || width < 12 || height < 7 {
		width, height = 80, 24
	}
	boxWidth := min(88, width-4)
	innerWidth := max(1, boxWidth-4)
	lines := wrapConfirmLabel(label, innerWidth)
	visibleLines := min(len(lines), max(1, height-5))
	boxHeight := visibleLines + 3 // border + prompt row
	if boxHeight > height-2 {
		boxHeight = height - 2
		visibleLines = max(1, boxHeight-3)
	}
	left := max(1, (width-boxWidth)/2+1)
	top := max(1, (height-boxHeight)/2+1)
	scroll := 0
	pal := theme.Current()
	fg, bg := pal.MenuFG, pal.MenuBG
	if fg == "" {
		fg = "37"
	}
	if bg == "" {
		bg = "48;2;48;64;52"
	}
	style := "\x1b[" + fg + ";" + bg + "m"
	reset := "\x1b[0m"
	render := func() {
		scroll = min(scroll, max(0, len(lines)-visibleLines))
		var frame strings.Builder
		frame.WriteString("\x1b7")
		for row := 0; row < boxHeight; row++ {
			fmt.Fprintf(&frame, "\x1b[%d;%dH", top+row, left)
			content := ""
			switch row {
			case 0:
				content = "┌" + strings.Repeat("─", boxWidth-2) + "┐"
			case boxHeight - 1:
				content = "└" + strings.Repeat("─", boxWidth-2) + "┘"
			case boxHeight - 2:
				content = "│ " + ansi.Truncate(prompt, innerWidth, "…") + strings.Repeat(" ", max(0, innerWidth-visibleWidth(ansi.Truncate(prompt, innerWidth, "…")))) + " │"
			default:
				idx := scroll + row - 1
				text := ""
				if idx < len(lines) {
					text = ansi.Truncate(lines[idx], innerWidth, "…")
				}
				content = "│ " + text + strings.Repeat(" ", max(0, innerWidth-visibleWidth(text))) + " │"
			}
			if e.Color {
				fmt.Fprintf(&frame, "%s%s%s", style, content, reset)
			} else {
				frame.WriteString(content)
			}
		}
		frame.WriteString("\x1b8")
		_, _ = e.out.Write([]byte(frame.String()))
	}
	render()
	defer func() {
		if e.RestoreFrame != nil {
			e.RestoreFrame()
		} else {
			// Clear only the card rectangle; pinned/editor content is then repainted.
			var clear strings.Builder
			clear.WriteString("\x1b7")
			for row := 0; row < boxHeight; row++ {
				fmt.Fprintf(&clear, "\x1b[%d;%dH%s", top+row, left, strings.Repeat(" ", boxWidth))
			}
			clear.WriteString("\x1b8")
			_, _ = e.out.Write([]byte(clear.String()))
			e.PaintBottom()
		}
	}()

	for {
		k, text, readErr := e.input.nextRaw()
		if readErr != nil {
			return false, readErr
		}
		if k == keyUp || k == keyPageUp {
			scroll = max(0, scroll-boolInt(k == keyPageUp, max(1, visibleLines-1), 1))
			render()
			continue
		}
		if k == keyDown || k == keyPageDown {
			scroll = min(max(0, len(lines)-visibleLines), scroll+boolInt(k == keyPageDown, max(1, visibleLines-1), 1))
			render()
			continue
		}
		if k == 3 || k == 4 || k == 0x1b || k == 13 || k == 10 {
			return false, nil
		}
		if k == keyText {
			switch strings.ToLower(text) {
			case "y":
				return true, nil
			case "n":
				return false, nil
			}
		}
	}
}

func wrapConfirmLabel(label string, width int) []string {
	var lines []string
	for _, raw := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(label, "\r\n", "\n"), "\r", ""), "\n") {
		// Strip terminal controls before wrapping so a command cannot move the cursor.
		plain := safeTopLine(raw, 1<<20)
		wrapped := strings.Split(ansi.Hardwrap(plain, max(1, width), true), "\n")
		lines = append(lines, wrapped...)
	}
	return lines
}

func boolInt(condition bool, yes, no int) int {
	if condition {
		return yes
	}
	return no
}
