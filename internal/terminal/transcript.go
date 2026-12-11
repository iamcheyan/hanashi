package terminal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

// BrowserPolicy describes navigation bindings supplied by a browser plugin manifest.
// Actions: quit, up, down, page-up, page-down, top, bottom, left, right, home, end, export.
type BrowserPolicy struct {
	Bindings map[string]string `json:"bindings"`
}

// ParseBrowserPolicy decodes manifest behavior data without granting it terminal ownership.
func ParseBrowserPolicy(data []byte) (BrowserPolicy, error) {
	var p BrowserPolicy
	if err := json.Unmarshal(data, &p); err != nil {
		return BrowserPolicy{}, err
	}
	if len(p.Bindings) == 0 {
		return BrowserPolicy{}, errors.New("browser policy has no bindings")
	}
	for key, action := range p.Bindings {
		if len([]rune(key)) != 1 || !validBrowserAction(action) {
			return BrowserPolicy{}, fmt.Errorf("invalid browser binding %q: %q", key, action)
		}
	}
	return p, nil
}

func validBrowserAction(action string) bool {
	switch action {
	case "quit", "up", "down", "page-up", "page-down", "top", "bottom", "left", "right", "home", "end", "export":
		return true
	}
	return false
}

type transcriptView struct {
	rows                        []string
	row, column, preferred, top int
	policy                      BrowserPolicy
}

func (v *transcriptView) move(k key, text string, page int) bool {
	action := ""
	switch k {
	case 0x1b, 3:
		action = "quit"
	case keyUp:
		action = "up"
	case keyDown:
		action = "down"
	case keyPageUp:
		action = "page-up"
	case keyPageDown:
		action = "page-down"
	case keyLeft:
		action = "left"
	case keyRight:
		action = "right"
	case keyHome:
		action = "home"
	case keyEnd:
		action = "end"
	case keyText:
		action = v.policy.Bindings[text]
	}
	step := 0
	switch action {
	case "quit", "export":
		return false
	case "up":
		step = -1
	case "down":
		step = 1
	case "page-up":
		step = -page
		v.top += step
	case "page-down":
		step = page
		v.top += step
	case "top":
		step = -v.row
	case "bottom":
		step = len(v.rows) - 1 - v.row
	case "left":
		v.preferred = max(0, v.column-1)
	case "right":
		v.preferred = v.column + 1
	case "home":
		v.preferred = 0
	case "end":
		v.preferred = ansi.StringWidth(v.rows[v.row])
	}
	v.row = max(0, min(len(v.rows)-1, v.row+step))
	line := ansi.Strip(v.rows[v.row])
	limit := v.preferred
	movingRight := action == "right"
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
	if action == "left" || action == "home" || action == "end" || action == "right" {
		v.preferred = v.column
	}
	return true
}

// BrowseTranscript opens the read-only conversation browser outside an input prompt.
func (e *Editor) BrowseTranscript(transcript func(int) string) error {
	if e.in == nil || transcript == nil || e.BrowserPolicy == nil {
		return errors.New("conversation browser unavailable")
	}
	previous, export := e.Transcript, e.TranscriptExport
	e.Transcript, e.TranscriptExport = transcript, nil
	defer func() { e.Transcript, e.TranscriptExport = previous, export }()
	return e.browseTranscript(int(e.in.Fd()))
}

var errBusyBrowserPaused = errors.New("busy conversation browser paused for a prompt")

// browseTranscript uses a temporary screen so the conversation and draft on
// the main screen stay exactly where they were when browsing began.
func (e *Editor) browseTranscript(fd int) error { return e.browseTranscriptUntil(fd, nil) }

func (e *Editor) browseTranscriptUntil(fd int, pause <-chan bool) (err error) {
	if e.BrowserPolicy == nil || e.Transcript == nil {
		return errors.New("conversation browser unavailable")
	}
	defer func() {
		e.input.alt = false
		_, restore := io.WriteString(e.out, "\x1b[?1049l")
		if e.anchor.active {
			// DECSTBM can be shared by the main and alternate buffers.
			_, margin := fmt.Fprintf(e.out, "\x1b7\x1b[%d;%dr\x1b8", e.anchor.topLines+1, e.anchor.height-e.anchor.lines)
			restore = errors.Join(restore, margin)
		}
		_, show := io.WriteString(e.out, "\x1b[?25h")
		err = errors.Join(err, restore, show)
	}()
	// Hide before switching screens so the initial cursor position cannot flash.
	if _, err = io.WriteString(e.out, "\x1b[?25l\x1b[?1049h\x1b[?25l\x1b[r"); err != nil {
		return err
	}
	v := transcriptView{row: -1, policy: *e.BrowserPolicy}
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
		topRows := 0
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
				fmt.Fprintf(&frame, "\x1b[%d;1H%s", topRows+i+1, highlightTranscriptRow(row, width))
			} else {
				fmt.Fprintf(&frame, "\x1b[%d;1H%s", topRows+i+1, row)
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
		if e.top != nil {
			appendTopOverlay(&frame, e.top(w), w, height)
		}
		// Keep the navigation position in the view, away from the hardware cursor.
		frame.WriteString("\x1b[?25l")
		if _, err = io.WriteString(e.out, frame.String()); err != nil {
			return err
		}
		if pause != nil {
			select {
			case paused := <-pause:
				if paused {
					return errBusyBrowserPaused
				}
			default:
			}
			ready, waitErr := waitTerminalInput(fd, 75*time.Millisecond)
			if waitErr != nil {
				return waitErr
			}
			if !ready {
				continue
			}
		}
		k, text, readErr := e.input.nextRaw()
		if readErr != nil {
			return readErr
		}
		page := max(1, visible-1)
		if k == keyText && v.policy.Bindings[text] == "export" && e.TranscriptExport != nil {
			path, exportErr := e.TranscriptExport()
			if exportErr != nil {
				return exportErr
			}
			if _, err = fmt.Fprintf(e.out, "\x1b[H\x1b[2JExported session to %s", cleanText(path)); err != nil {
				return err
			}
			continue
		}
		if !v.move(k, text, page) {
			return nil
		}
	}
}

const transcriptHighlight = "\x1b[48;2;48;64;52m"

func highlightTranscriptRow(row string, width int) string {
	row = strings.ReplaceAll(row, "\x1b[0m", "\x1b[0m"+transcriptHighlight)
	padding := max(0, width-ansi.StringWidth(row))
	return transcriptHighlight + row + strings.Repeat(" ", padding) + "\x1b[0m"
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
