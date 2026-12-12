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
	"github.com/iamcheyan/hoshi/internal/theme"
	"github.com/rivo/uniseg"
	"golang.org/x/term"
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

// DefaultBrowserPolicy is the built-in read-only navigation used when the
// optional vim-browser plugin supplies no bindings. It keeps explicit browsing
// (Esc while browsing is enabled, or opening a session from /resume) working
// without requiring the plugin, while plugins can still override every key.
func DefaultBrowserPolicy() BrowserPolicy {
	return BrowserPolicy{Bindings: map[string]string{
		"q": "quit", "i": "quit", "I": "quit", "a": "quit", "A": "quit", "o": "quit", "O": "quit",
		"k": "up", "j": "down", "K": "page-up", "J": "page-down", "v": "visual", "y": "copy",
		"g": "top", "G": "bottom", "h": "left", "l": "right",
		"0": "home", "$": "end", "e": "export",
	}}
}

func validBrowserAction(action string) bool {
	switch action {
	case "quit", "browse", "up", "down", "page-up", "page-down", "top", "bottom", "left", "right", "home", "end", "export", "visual", "copy":
		return true
	}
	return false
}

type transcriptView struct {
	rows                        []string
	row, column, preferred, top int
	policy                      BrowserPolicy
	visual                      bool
	visualLine                  bool
	visualStart                 int
	visualColumn                int
	mouseRow, mouseColumn       int
	viewportDetached            bool
}

// Wheel scrolling moves the viewport alone, leaving the reading cursor and any
// visual selection anchored to their original document rows.
func (v *transcriptView) scrollViewport(lines, visible int) {
	v.top = max(0, min(v.top+lines, len(v.rows)-visible))
	v.viewportDetached = true
}

func (v *transcriptView) move(k key, text string, page int) bool {
	action := ""
	switch k {
	case 0x1b, 3, '\r', '\n', keyNewline:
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
		switch text {
		case "i", "I", "a", "A", "o", "O":
			action = "quit"
		default:
			action = v.policy.Bindings[text]
		}
	}
	step := 0
	switch action {
	case "quit", "export", "browse", "copy":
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
func (e *Editor) BrowseTranscript(transcript func(int) string) (err error) {
	if e.in == nil || transcript == nil || e.BrowserPolicy == nil {
		return errors.New("conversation browser unavailable")
	}
	fd := int(e.in.Fd())
	if !term.IsTerminal(fd) {
		return errors.New("conversation browser requires an interactive terminal")
	}
	// Standalone callers (notably /resume after its selector exits) arrive in
	// cooked mode. The input editor already owns raw mode when it opens the
	// browser through Esc, but a selected Hoshi/Pi session does not.
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, term.Restore(fd, state)) }()
	e.input.fd = fd
	e.input.alt = false
	previous, export := e.Transcript, e.TranscriptExport
	e.Transcript, e.TranscriptExport = transcript, nil
	defer func() { e.Transcript, e.TranscriptExport = previous, export }()
	return e.browseTranscript(fd)
}

var errBusyBrowserPaused = errors.New("busy conversation browser paused for a prompt")

// browseTranscript uses a temporary screen so the conversation and draft on
// the main screen stay exactly where they were when browsing began.
func (e *Editor) browseTranscript(fd int) error { return e.browseTranscriptUntil(fd, nil) }

func (e *Editor) browseTranscriptUntil(fd int, pause <-chan bool) (err error) {
	if e.BrowserPolicy == nil || e.Transcript == nil {
		return errors.New("conversation browser unavailable")
	}
	var viewState *transcriptView
	defer func() {
		if viewState != nil && e.TranscriptPosition != nil {
			e.TranscriptPosition(viewState.top)
		}
		e.input.alt = false
		e.SetReadingMode(false, "")
		if e.OnBrowseMode != nil {
			e.OnBrowseMode(false)
		}
		var restore error
		if !e.InAltScreen {
			_, restore = io.WriteString(e.out, "\x1b[?1049l\x1b[?1006l\x1b[?1002l\x1b[?1000l")
		} else if e.RestoreFrame != nil {
			e.RestoreFrame()
		}
		if e.anchor.active {
			// DECSTBM can be shared by the main and alternate buffers.
			_, margin := fmt.Fprintf(e.out, "\x1b7\x1b[%d;%dr\x1b8", e.anchor.topLines+1, e.anchor.height-e.anchor.lines-e.anchor.composer)
			restore = errors.Join(restore, margin)
		}
		_, cursorStyle := io.WriteString(e.out, "\x1b[5 q")
		_, show := io.WriteString(e.out, "\x1b[?25h")
		restore = errors.Join(restore, cursorStyle)
		err = errors.Join(err, restore, show)
	}()
	// Hide before switching screens so the initial cursor position cannot flash.
	enter := "\x1b[?25l\x1b[?1049h\x1b[?25l\x1b[r"
	if e.InAltScreen {
		enter = "\x1b[?25l\x1b[H\x1b[2J\x1b[r"
	} else {
		// The application may be in ordinary scrollback mode, where mouse
		// reporting was never enabled. The reader owns it only for this screen.
		enter += "\x1b[?1000h\x1b[?1002h\x1b[?1006h"
	}
	if _, err = io.WriteString(e.out, enter); err != nil {
		return err
	}
	e.SetReadingMode(true, e.ReadingPlaceholder)
	_, _ = io.WriteString(e.out, "\x1b[2 q")
	if e.OnBrowseMode != nil {
		e.OnBrowseMode(true)
	}
	v := transcriptView{row: -1, policy: *e.BrowserPolicy}
	viewState = &v
	var width int
	var previous []string
	var deferred *inputEvent
redraw:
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
				entry := len(v.rows) - 1
				if e.TranscriptEntryRow != nil {
					entry = e.TranscriptEntryRow(width, visible)
				}
				v.row = min(max(0, entry), len(v.rows)-1)
				v.top = max(0, v.row-visible+1)
			}
			v.row = min(v.row, len(v.rows)-1)
			v.move(keyIgnore, "", 1)
		}
		v.top = max(0, min(v.top, len(v.rows)-visible))
		if !v.viewportDetached {
			v.top = max(v.row-visible+1, min(v.top, v.row))
		}
		var frame strings.Builder
		frame.WriteString("\x1b[?25l")
		lines := make([]string, height)
		for i, row := range v.rows[v.top:min(v.top+visible, len(v.rows))] {
			absolute := v.top + i
			if e.mouseSelecting {
				row = highlightSelection(row, absolute, e.mouseStartRow, e.mouseStartCol, v.mouseRow, v.mouseColumn)
			} else if v.visual {
				row = highlightSelection(row, absolute, v.visualStart, v.visualColumn, v.row, v.column)
			}
			lines[topRows+i] = row
		}
		if promptRow > 1 && width > 1 {
			help := ""
			if e.TranscriptHelp != nil && width > 2 {
				help = truncatePlain(singleLine(e.TranscriptHelp()), width-2)
			}
			if e.Color {
				pal := theme.Current()
				help = "\x1b[" + pal.Prompt + "m‹ \x1b[39m\x1b[" + pal.Info + "m" + help + "\x1b[0m"
			} else {
				help = "‹ " + help
			}
			lines[promptRow-1] = help
		}
		for i, line := range footer {
			lines[promptRow+i] = line
		}
		for i, line := range lines {
			if len(previous) != len(lines) || previous[i] != line {
				fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K%s", i+1, line)
			}
		}
		previous = lines
		if e.top != nil {
			appendTopOverlay(&frame, e.top(w), w, height)
		}
		if v.row >= v.top && v.row < v.top+visible {
			fmt.Fprintf(&frame, "\x1b[%d;%dH\x1b[2 q\x1b[?25h", topRows+v.row-v.top+1, v.column+1)
		} else {
			frame.WriteString("\x1b[?25l")
		}
		if _, err = io.WriteString(e.out, frame.String()); err != nil {
			return err
		}
		// Refresh a resized viewport before interpreting mouse coordinates.
		// Waiting directly for a key can otherwise leave the old-sized frame
		// on screen until the first click, making that click target stale rows.
		if fd >= 0 && deferred == nil {
			for e.input.r.Buffered() == 0 {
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
				newWidth, newHeight := terminalSize(fd)
				if newWidth != w || newHeight != height {
					continue redraw
				}
				if ready {
					break
				}
			}
		}
		var k key
		var text string
		if deferred != nil {
			k, text = deferred.key, deferred.text
			deferred = nil
		} else {
			var readErr error
			k, text, readErr = e.input.nextRaw()
			if readErr != nil {
				return readErr
			}
		}
		if k == 0x1b && e.wheelScrollInterrupted(k) {
			continue
		}
		if k != keyWheelUp && k != keyWheelDown && k != 0x1b {
			e.wheelSuppressedUntil = time.Time{}
		}
		if pause != nil && k == 0x1b {
			// While generation is active, Esc from the reader returns to the
			// live view instead of preserving the historical scroll position.
			v.row = max(0, len(v.rows)-1)
			v.top = max(0, len(v.rows)-visible)
			v.viewportDetached = false
			return nil
		}
		page := max(1, visible-1)
		if k == keyMousePress || k == keyMouseDrag || k == keyMouseRelease {
			col, row, ok := mousePosition(text)
			if !ok {
				continue
			}
			if k == keyMousePress {
				e.mouseSelecting = row >= topRows && row < topRows+visible && v.top+row-topRows < len(v.rows)
				if e.mouseSelecting {
					v.row = v.top + row - topRows
					v.preferred = col
					v.move(keyIgnore, "", 1)
					v.viewportDetached = false
					e.mouseStartRow, e.mouseStartCol = v.row, v.column
					v.mouseRow, v.mouseColumn = v.row, v.column
				}
			} else if e.mouseSelecting {
				row = max(0, min(row-topRows, visible-1)) + v.top
				v.mouseRow, v.mouseColumn = min(row, len(v.rows)-1), col
				if k == keyMouseRelease {
					e.mouseSelecting = false
					if row != e.mouseStartRow || col != e.mouseStartCol {
						e.copySelection(selectedText(v.rows, e.mouseStartRow, e.mouseStartCol, v.mouseRow, col))
					}
				}
			}
			continue
		}
		if k == keyWheelUp || k == keyWheelDown {
			if e.wheelScrollInterrupted(k) {
				continue
			}
			applyWheel := func(wheel key) {
				lines := -3
				if wheel == keyWheelDown {
					lines = 3
				}
				v.scrollViewport(lines, visible)
			}
			applyWheel(k)
			// Coalesce buffered wheel packets and look for Esc before repainting.
			// This keeps a large mouse-event backlog from making the reader feel
			// stuck and lets Esc stop the remainder of that burst immediately.
			for e.input.r.Buffered() > 0 {
				next, nextText, nextErr := e.input.nextRaw()
				if nextErr != nil {
					return nextErr
				}
				if next == 0x1b && e.wheelScrollInterrupted(next) {
					continue
				}
				if next == keyWheelUp || next == keyWheelDown {
					if !e.wheelScrollInterrupted(next) {
						applyWheel(next)
					}
					continue
				}
				if next != 0x1b {
					e.wheelSuppressedUntil = time.Time{}
				}
				deferred = &inputEvent{key: next, text: nextText}
				break
			}
			continue
		}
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
		if k == keyText && (text == "v" || text == "V") {
			if v.viewportDetached && !v.visual {
				v.row = min(max(v.row, v.top), min(len(v.rows)-1, v.top+visible-1))
				v.viewportDetached = false
			}
			if v.visual && (text == "v" && !v.visualLine || text == "V" && v.visualLine) {
				v.visual = false
				v.visualLine = false
				_, _ = io.WriteString(e.out, "\x1b[5 q")
				continue
			}
			v.visual = true
			v.visualLine = text == "V"
			v.visualStart = v.row
			v.visualColumn = v.column
			_, _ = io.WriteString(e.out, "\x1b[2 q")
			continue
		}
		if k == keyText && text == "y" && v.visual {
			selected := selectedText(v.rows, v.visualStart, v.visualColumn, v.row, v.column)
			if v.visualLine {
				start, end := min(v.visualStart, v.row), max(v.visualStart, v.row)
				var lines strings.Builder
				for i := start; i <= end && i < len(v.rows); i++ {
					lines.WriteString(ansi.Strip(v.rows[i]))
					lines.WriteByte('\n')
				}
				selected = lines.String()
			}
			e.copySelection(selected)
			v.visual = false
			v.visualLine = false
			_, _ = io.WriteString(e.out, "\x1b[5 q")
			continue
		}
		// Keyboard navigation resumes from the visible portion of the document.
		if v.viewportDetached && (k == keyUp || k == keyDown || k == keyPageUp || k == keyPageDown || k == keyLeft || k == keyRight || k == keyHome || k == keyEnd || k == keyText && (v.policy.Bindings[text] == "up" || v.policy.Bindings[text] == "down" || v.policy.Bindings[text] == "page-up" || v.policy.Bindings[text] == "page-down" || v.policy.Bindings[text] == "top" || v.policy.Bindings[text] == "bottom" || v.policy.Bindings[text] == "left" || v.policy.Bindings[text] == "right" || v.policy.Bindings[text] == "home" || v.policy.Bindings[text] == "end")) {
			v.row = min(max(v.row, v.top), min(len(v.rows)-1, v.top+visible-1))
			v.viewportDetached = false
		}
		if !v.move(k, text, page) {
			_, _ = io.WriteString(e.out, "\x1b[5 q")
			// Persist the same viewport that would have been painted after this
			// key. In particular, Esc/a can arrive immediately after j/k, before
			// the next draw iteration has clamped the viewport around the cursor.
			v.top = max(0, min(v.top, len(v.rows)-visible))
			if !v.viewportDetached {
				v.top = max(v.row-visible+1, min(v.top, v.row))
			}
			v.top = max(0, v.top)
			return nil
		}
	}
}

// transcriptHighlightSeq is the reader's focus-row background sequence.
func transcriptHighlightSeq() string { return "\x1b[" + theme.Current().FocusBG + "m" }

func highlightTranscriptRow(row string, width int) string {
	highlight := transcriptHighlightSeq()
	row = strings.ReplaceAll(row, "\x1b[0m", "\x1b[0m"+highlight)
	padding := max(0, width-ansi.StringWidth(row))
	return highlight + row + strings.Repeat(" ", padding) + "\x1b[0m"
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
