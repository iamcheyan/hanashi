package terminal

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

type transcriptView struct {
	rows                        []string
	row, column, preferred, top int
}

func (v *transcriptView) move(k key, text string, page int) bool {
	step := 0
	switch {
	case k == 0x1b || k == 3 || (k == keyText && (text == "q" || text == "i" || text == "a" || text == "A")):
		return false
	case k == keyUp:
		step = -1
	case k == keyDown:
		step = 1
	case k == keyPageUp || (k == keyText && text == "K"):
		step = -page
		v.top += step
	case k == keyPageDown || (k == keyText && text == "J"):
		step = page
		v.top += step
	case k == keyText && text == "k":
		step = -1
	case k == keyText && text == "j":
		step = 1
	case k == keyText && text == "g":
		step = -v.row
	case k == keyText && text == "G":
		step = len(v.rows) - 1 - v.row
	case k == keyText && text == "e":
		return false
	case k == keyLeft || (k == keyText && text == "h"):
		v.preferred = max(0, v.column-1)
	case k == keyRight || (k == keyText && text == "l"):
		v.preferred = v.column + 1
	case k == keyHome || (k == keyText && text == "0"):
		v.preferred = 0
	case k == keyEnd || (k == keyText && text == "$"):
		v.preferred = ansi.StringWidth(v.rows[v.row])
	}
	v.row = max(0, min(len(v.rows)-1, v.row+step))
	line := ansi.Strip(v.rows[v.row])
	limit := v.preferred
	movingRight := k == keyRight || (k == keyText && text == "l")
	g := uniseg.NewGraphemes(line)
	col := 0
	v.column = 0
	for g.Next() {
		if movingRight && col >= limit {
			v.column = col
			break
		}
		if !movingRight && col > limit {
			break
		}
		v.column = col
		col += g.Width()
	}
	if k == keyLeft || k == keyHome || k == keyEnd || movingRight || (k == keyText && (text == "h" || text == "0" || text == "$")) {
		v.preferred = v.column
	}
	return true
}

// BrowseTranscript opens the read-only conversation browser outside an input prompt.
func (e *Editor) BrowseTranscript(transcript func(int) string) error {
	if e.in == nil || transcript == nil {
		return errors.New("conversation browser unavailable")
	}
	previous, export := e.Transcript, e.TranscriptExport
	e.Transcript, e.TranscriptExport = transcript, nil
	defer func() { e.Transcript, e.TranscriptExport = previous, export }()
	return e.browseTranscript(int(e.in.Fd()))
}

// browseTranscript uses a temporary screen so the conversation and draft on
// the main screen stay exactly where they were when browsing began.
func (e *Editor) browseTranscript(fd int) (err error) {
	defer func() {
		e.input.alt = false
		_, restore := io.WriteString(e.out, "\x1b[?1049l")
		if e.anchor.active {
			// DECSTBM can be shared by the main and alternate buffers.
			_, margin := fmt.Fprintf(e.out, "\x1b7\x1b[1;%dr\x1b8", e.anchor.height-e.anchor.lines)
			restore = errors.Join(restore, margin)
		}
		_, show := io.WriteString(e.out, "\x1b[?25h")
		err = errors.Join(err, restore, show)
	}()
	// Hide before switching screens so the initial cursor position cannot flash.
	if _, err = io.WriteString(e.out, "\x1b[?25l\x1b[?1049h\x1b[?25l\x1b[r"); err != nil {
		return err
	}
	v := transcriptView{row: -1}
	var width int
	for {
		w, height := terminalSize(fd)
		var footer []string
		if e.bottom != nil && height >= 3 {
			footer = e.bottom(w)
			if len(footer) >= height-1 {
				footer = nil
			}
		}
		promptRow := height - len(footer)
		visible := max(1, promptRow-1)
		if width != w {
			width = w
			v.rows = transcriptRows(e.Transcript(width), width)
			if v.row < 0 {
				v.row = len(v.rows) - 1
			}
			v.row = min(v.row, len(v.rows)-1)
			v.move(keyIgnore, "", 1)
		}
		v.top = max(0, min(v.top, len(v.rows)-visible))
		v.top = max(v.row-visible+1, min(v.top, v.row))
		var frame strings.Builder
		frame.WriteString("\x1b[?25l\x1b[H\x1b[2J")
		for i, row := range v.rows[v.top:min(v.top+visible, len(v.rows))] {
			if v.top+i == v.row {
				fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[7m%s\x1b[0m", i+1, row)
			} else {
				fmt.Fprintf(&frame, "\x1b[%d;1H%s", i+1, row)
			}
		}
		if promptRow > 1 && width > 1 {
			help := ""
			if e.TranscriptHelp != nil && width > 2 {
				help = truncatePlain(singleLine(e.TranscriptHelp()), width-2)
			}
			if e.Color {
				help = "\x1b[1;35m✦ \x1b[0;36m" + help + "\x1b[0m"
			} else {
				help = "✦ " + help
			}
			fmt.Fprintf(&frame, "\x1b[%d;1H%s", promptRow, help)
		}
		for i, line := range footer {
			fmt.Fprintf(&frame, "\x1b[%d;1H%s", promptRow+i+1, line)
		}
		// Keep the navigation position in the view, away from the hardware cursor.
		frame.WriteString("\x1b[?25l")
		if _, err := io.WriteString(e.out, frame.String()); err != nil {
			return err
		}
		k, text, err := e.input.next()
		if err != nil {
			return err
		}
		page := max(1, visible-1)
		if k == keyText && text == "e" && e.TranscriptExport != nil {
			path, exportErr := e.TranscriptExport()
			if exportErr != nil {
				return exportErr
			}
			if _, err := fmt.Fprintf(e.out, "\x1b[H\x1b[2JExported session to %s", cleanText(path)); err != nil {
				return err
			}
			continue
		}
		if !v.move(k, text, page) {
			return nil
		}
	}
}

var transcriptStyle = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Keep SGR colors across wraps and make every row safe to draw independently.
func transcriptRows(text string, width int) []string {
	var safe strings.Builder
	start := 0
	for _, loc := range transcriptStyle.FindAllStringIndex(text, -1) {
		safe.WriteString(cleanText(text[start:loc[0]]))
		safe.WriteString(text[loc[0]:loc[1]])
		start = loc[1]
	}
	safe.WriteString(cleanText(text[start:]))
	wrapped := ansi.Hardwrap(strings.ReplaceAll(strings.TrimRight(safe.String(), "\n"), "\t", "    "), width, true)
	rows := strings.Split(wrapped, "\n")
	var active strings.Builder
	for i, row := range rows {
		rows[i] = active.String() + row
		for _, style := range transcriptStyle.FindAllString(row, -1) {
			if style == "\x1b[0m" || style == "\x1b[m" {
				active.Reset()
			} else {
				active.WriteString(style)
			}
		}
		if active.Len() > 0 {
			rows[i] += "\x1b[0m"
		}
	}
	return rows
}
