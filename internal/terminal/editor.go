// Package terminal provides a reusable multiline chat draft editor for Unix terminals.
package terminal

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/theme"
	"golang.org/x/term"
)

// ErrInterrupted is returned when Ctrl+C cancels the draft.
var ErrInterrupted = errors.New("input interrupted")

// ErrInterruptedEmpty wraps ErrInterrupted when Ctrl+C is pressed on an empty prompt.
var ErrInterruptedEmpty = fmt.Errorf("%w: empty", ErrInterrupted)

// Part is ordinary text, an atomic image, or an atomic pasted text block.
// Read returns draft order without display labels. Expand Paste to its actual
// text before building a request; it must never be interpreted as a command.
type Part struct {
	Text      string
	Image     *chat.Image
	Paste     *string
	File      *FilePart
	Transient bool
}

// FilePart is a named snapshot of a text file, expanded only when sending.
type FilePart struct{ Name, Text string }

// Completion is an editor replacement and its menu label.
type Completion struct {
	Value string
	Label string
}

// Editor owns input buffering and in-memory text history between reads. Use it
// serially, and do not read from its input elsewhere while editing.
type Editor struct {
	// VimMode is retained for source compatibility; it does not enable browsing.
	VimMode bool
	// BrowserPolicy enables browsing with plugin-supplied navigation bindings.
	// A nil policy disables all browser entry points.
	BrowserPolicy *BrowserPolicy
	// Transcript renders the current conversation for the given terminal width.
	Transcript func(width int) string
	// TranscriptHelp labels the conversation browser and lists its controls.
	TranscriptHelp     func() string
	TranscriptEntryRow func(width, visible int) int
	TranscriptPosition func(topRow int)
	OnBrowseMode       func(bool)
	TranscriptExport   func() (string, error)
	TranscriptCopy     func(string) error
	// ImageLabel optionally supplies a plain-text label for an attachment. It
	// is for display only; nil or an empty result uses the default label.
	ImageLabel func(chat.Image) string
	// PasteLabel receives the stable paste number and the line count.
	PasteLabel func(number, lines, chars int) string
	ReadFile   func(string) (Part, error)
	// Complete optionally handles Tab completion on a single-line plain text draft.
	// Return a non-empty replacement to update the input directly, or multiple
	// candidates to let the user choose interactively.
	Complete func(current string) (replacement string, candidates []string)
	// Suggest supplies live slash-command suggestions below the input.
	Suggest func(current string) []Completion
	// OnHotkey optionally handles Ctrl+O (15) tool output and Ctrl+T (20) live mode cycling
	// without clearing the current draft.
	OnHotkey func(key byte) (status string, handled bool)
	// BusyHotkey handles display-only shortcuts while the model is running.
	BusyHotkey func(byte) bool
	// OnIdle polls background work while the user is editing.
	OnIdle func() string
	// BusyQueue receives a submitted line while a model request is running.
	// followUp distinguishes Alt+Enter from ordinary Enter.
	BusyQueue   func(parts []Part, followUp bool)
	BusyRestore func() []Part
	BusyPaste   func() (chat.Image, error)
	BusyError   func(error)
	// Color enables subtle ANSI styling on interactive prompts and selectors.
	Color bool
	// Placeholder is faint hint text displayed when the interactive draft is empty.
	Placeholder        string
	ReadingPlaceholder string
	// IsTransientCommand marks UI commands whose submitted text should neither
	// enter the transcript nor the arrow/Ctrl+R prompt history.
	IsTransientCommand func(string) bool

	in      *os.File
	out     io.Writer
	input   input
	history []historyEntry
	bottom  func(int) []string
	top     func(int) []string
	// HeaderRows reserves a top bar outside the scrolling body; ComposerRows
	// reserves input rows above the footer for full-screen mode.
	HeaderRows   int
	ComposerRows int
	// InAltScreen marks that the caller already switched to the alternate
	// screen, so the reader must not switch buffers again.
	InAltScreen bool
	// RestoreFrame restores the chat surface after a full-screen overlay closes.
	RestoreFrame func()
	// RestoreRegion repaints rows covered by a completion overlay.
	RestoreRegion                func(top, left, width, height int)
	PaintOverlay                 func(top, left int, rows []string)
	OnScroll                     func(int)
	OnScrollLines                func(int)
	OnCancelScroll               func()
	OnMouseSelection             func(bool, int, int, int, int)
	MouseRows                    func() []string
	ChatOutput                   io.Writer
	PaintBody                    func()
	FrameInvalidation            uint64
	activeScreen                 *screen
	topOverlay                   []string
	anchor                       bottomAnchor
	mouseStartRow, mouseStartCol int
	mouseSelecting               bool
	mouseRows                    []string
	lastWheelEvent               time.Time
	wheelSuppressedUntil         time.Time
}

func mousePosition(text string) (int, int, bool) {
	x, y, ok := strings.Cut(text, ";")
	col, errX := strconv.Atoi(x)
	row, errY := strconv.Atoi(y)
	return col - 1, row - 1, ok && errX == nil && errY == nil && col > 0 && row > 0
}

func selectedText(rows []string, r1, c1, r2, c2 int) string {
	if len(rows) == 0 {
		return ""
	}
	r1 = max(0, min(r1, len(rows)-1))
	r2 = max(0, min(r2, len(rows)-1))
	if r1 > r2 || r1 == r2 && c1 > c2 {
		r1, r2, c1, c2 = r2, r1, c2, c1
	}
	var result []string
	for i := r1; i <= r2; i++ {
		line := ansi.Strip(rows[i])
		start, end := 0, ansi.StringWidth(line)
		if i == r1 {
			start = max(0, c1)
		}
		if i == r2 {
			end = min(end, c2+1)
		}
		result = append(result, ansi.Cut(line, start, max(start, end)))
	}
	return strings.Join(result, "\n")
}

func highlightSelection(row string, line, r1, c1, r2, c2 int) string {
	if r1 > r2 || r1 == r2 && c1 > c2 {
		r1, r2, c1, c2 = r2, r1, c2, c1
	}
	if line < r1 || line > r2 {
		return row
	}
	width := ansi.StringWidth(row)
	start, end := 0, width
	if line == r1 {
		start = max(0, min(c1, width))
	}
	if line == r2 {
		end = max(start, min(c2+1, width))
	}
	if end <= start {
		return row
	}
	bg := "\x1b[" + theme.Current().FocusBG + "m"
	selection := strings.ReplaceAll(ansi.Cut(row, start, end), "\x1b[0m", "\x1b[0m"+bg)
	return ansi.Cut(row, 0, start) + bg + selection + "\x1b[0m" + ansi.Cut(row, end, width)
}

func (e *Editor) copySelection(text string) {
	if text == "" {
		return
	}
	if e.TranscriptCopy != nil {
		_ = e.TranscriptCopy(text)
	}
	_, _ = fmt.Fprintf(e.out, "\x1b]52;c;%s\a", base64.StdEncoding.EncodeToString([]byte(text)))
}

// handleTranscriptMouse owns drag selection in every editor state, including
// the raw-input watcher used while the model is streaming.
func (e *Editor) handleTranscriptMouse(k key, text string) bool {
	if k != keyMousePress && k != keyMouseDrag && k != keyMouseRelease {
		return false
	}
	col, row, ok := mousePosition(text)
	top, bottom := e.BodyRegion()
	if !ok || e.Transcript == nil || !e.InAltScreen {
		return true
	}
	if k == keyMousePress {
		if s := e.activeScreen; s != nil && s.popupHeight > 0 && row+1 >= s.popupTop && row+1 < s.popupTop+s.popupHeight && col+1 >= s.popupLeft && col+1 < s.popupLeft+s.popupWidth {
			return true
		}
		e.mouseSelecting = row+1 >= top && row+1 <= bottom
		if e.mouseSelecting {
			if e.MouseRows != nil {
				e.mouseRows = e.MouseRows()
			}
			e.mouseStartRow, e.mouseStartCol = row, col
			if e.OnMouseSelection != nil {
				e.OnMouseSelection(true, row, col, row, col)
			}
		}
	} else if k == keyMouseDrag && e.mouseSelecting {
		row = max(top-1, min(row, bottom-1))
		if e.OnMouseSelection != nil {
			e.OnMouseSelection(true, e.mouseStartRow, e.mouseStartCol, row, col)
		}
	} else if k == keyMouseRelease && e.mouseSelecting {
		e.mouseSelecting = false
		if e.OnMouseSelection != nil {
			e.OnMouseSelection(false, 0, 0, 0, 0)
		}
		row = max(top-1, min(row, bottom-1))
		if row != e.mouseStartRow || col != e.mouseStartCol {
			if e.mouseRows != nil {
				e.copySelection(selectedText(e.mouseRows, e.mouseStartRow-(top-1), e.mouseStartCol, row-(top-1), col))
				e.mouseRows = nil
				return true
			}
			width, _ := terminalSize(int(e.in.Fd()))
			rows := transcriptRows(e.Transcript(width), width)
			first := 0
			if e.TranscriptEntryRow != nil {
				first = max(0, e.TranscriptEntryRow(width, bottom-top+1)-(bottom-top))
			}
			e.copySelection(selectedText(rows, first+e.mouseStartRow-(top-1), e.mouseStartCol, first+row-(top-1), col))
		}
	}
	return true
}

func (e *Editor) scrollChat(k key) bool {
	switch k {
	case keyPageUp, keyPageDown:
		if e.OnScroll == nil {
			return false
		}
		direction := 1
		if k == keyPageDown {
			direction = -1
		}
		e.OnScroll(direction)
		return true
	case keyWheelUp, keyWheelDown:
		if e.wheelScrollInterrupted(k) {
			return true
		}
		if e.OnScrollLines == nil {
			return false
		}
		direction := 3
		if k == keyWheelDown {
			direction = -3
		}
		e.OnScrollLines(direction)
		return true
	}
	return false
}

// wheelScrollInterrupted makes Esc cancel a recent burst of mouse-wheel input
// and ignores already-buffered wheel packets for a short settling window.
func (e *Editor) wheelScrollInterrupted(k key) bool {
	now := time.Now()
	switch k {
	case keyWheelUp, keyWheelDown:
		if !e.wheelSuppressedUntil.IsZero() {
			if now.Before(e.wheelSuppressedUntil) {
				return true
			}
			e.wheelSuppressedUntil = time.Time{}
		}
		e.lastWheelEvent = now
		return false
	case 0x1b:
		if !e.lastWheelEvent.IsZero() && now.Sub(e.lastWheelEvent) < 500*time.Millisecond {
			e.lastWheelEvent = time.Time{}
			e.wheelSuppressedUntil = now.Add(300 * time.Millisecond)
			if e.OnCancelScroll != nil {
				e.OnCancelScroll()
			}
			return true
		}
		e.wheelSuppressedUntil = time.Time{}
	default:
		e.wheelSuppressedUntil = time.Time{}
	}
	return false
}

// SetBottom draws lines fixed to the bottom of the terminal while Read is active.
// Pass nil to stop. ReleaseBottom clears the scroll region on the way out.
func (e *Editor) SetBottom(lines func(int) []string) {
	e.bottom = lines
}

// SetOutput replaces the writer used for interactive drawing. Full-screen mode
// installs a background-aware writer here.
func (e *Editor) SetOutput(w io.Writer) { e.out = w }

func (e *Editor) SetReadingMode(reading bool, placeholder string) {
	if e == nil || e.activeScreen == nil {
		return
	}
	e.activeScreen.reading = reading
	e.activeScreen.readingPlaceholder = placeholder
	e.activeScreen.composerRows = nil
}

// InvalidateFrame forces the active composer and popup to repaint after an
// owning full-screen frame was cleared or reconstructed.
func (e *Editor) InvalidateFrame() {
	if e == nil {
		return
	}
	e.FrameInvalidation++
	if e.activeScreen != nil {
		e.activeScreen.composerRows = nil
		e.activeScreen.popupRows = nil
		e.activeScreen.popupHeight = 0
	}
}

// PositionComposer parks the cursor on the first composer row so overlays and
// menus that draw relative to the cursor stay inside the composer area.
func (e *Editor) PositionComposer() {
	if e == nil || e.out == nil || e.ComposerRows < 1 {
		return
	}
	_, height := terminalSize(int(e.in.Fd()))
	if row := e.RegionBottom(); row > 0 {
		fmt.Fprintf(e.out, "\x1b[%d;1H", row+1)
		return
	}
	if height > e.ComposerRows {
		fmt.Fprintf(e.out, "\x1b[%d;1H", height-e.ComposerRows)
	}
}

// RegionBottom reports the last scrolling-body row, or 0 when the region is
// not active. Body output uses it to stay above the composer.
func (e *Editor) RegionBottom() int {
	a := e.anchor
	if !a.active {
		return 0
	}
	return a.height - a.lines - a.composer
}

// BodyRegion reports the scrolling body rows, or zeros when inactive.
func (e *Editor) BodyRegion() (top, bottom int) {
	a := e.anchor
	if !a.active {
		return 0, 0
	}
	return a.topLines + 1, a.height - a.lines - a.composer
}

// SetTop supplies up to three transient notifications for a right-aligned
// overlay. Notifications never reserve rows in the transcript scroll region.
func (e *Editor) SetTop(lines func(int) []string) { e.top = lines }

// PaintTop draws transient notifications in the upper-right without reserving
// rows or changing the transcript's scroll region.
func (e *Editor) PaintTop() {
	if e.in == nil || e.top == nil || !term.IsTerminal(int(e.in.Fd())) {
		return
	}
	width, height := terminalSize(int(e.in.Fd()))
	pal := theme.Current()
	lines := e.top(width)
	var frame strings.Builder
	frame.WriteString("\x1b7")
	count := max(len(lines), len(e.topOverlay))
	for i := 0; i < count && i < height; i++ {
		oldWidth := 0
		if i < len(e.topOverlay) {
			oldWidth = visibleWidth(e.topOverlay[i])
		}
		line := ""
		if i < len(lines) {
			line = " " + safeTopLine(lines[i], max(0, width-2)) + " "
		}
		lineWidth := visibleWidth(line)
		column := max(1, width-max(oldWidth, lineWidth)+1)
		if line == "" {
			fmt.Fprintf(&frame, "\x1b[%d;%dH\x1b[0m%s", i+1, column, strings.Repeat(" ", oldWidth))
		} else {
			fmt.Fprintf(&frame, "\x1b[%d;%dH\x1b[%sm\x1b[%sm%s%s\x1b[0m", i+1, column, pal.NoticeBG, pal.NoticeFG, line, strings.Repeat(" ", max(0, oldWidth-lineWidth)))
		}
	}
	frame.WriteString("\x1b8")
	_, _ = io.WriteString(e.out, frame.String())
	e.topOverlay = make([]string, len(lines))
	for i, line := range lines {
		e.topOverlay[i] = " " + safeTopLine(line, max(0, width-2)) + " "
	}
}

// PaintBottom draws the footer and header immediately, including before the first Read.
func (e *Editor) PaintBottom() {
	if (e.bottom == nil && e.top == nil) || e.in == nil || !term.IsTerminal(int(e.in.Fd())) {
		return
	}
	s := screen{out: e.out, fd: int(e.in.Fd()), bottom: e.bottom, top: e.top, anchor: &e.anchor, header: e.HeaderRows, composer: e.ComposerRows}
	width, height, err := term.GetSize(s.fd)
	if err != nil || width == 0 || height == 0 {
		width, height = 80, 24
	}
	s.reserve(width, height)
	e.PaintTop()
}

// ReleaseBottom restores the full terminal scroll region and clears pinned rows.
func (e *Editor) ReleaseBottom() {
	if e.top != nil && e.in != nil && term.IsTerminal(int(e.in.Fd())) {
		previous := e.top
		e.top = func(int) []string { return nil }
		e.PaintTop()
		e.top = previous
	}
	if e.anchor.active {
		height := e.anchor.height
		if height < 1 {
			height = 1
		}
		var b strings.Builder
		b.WriteString("\x1b7")
		for i := 1; i <= e.anchor.topLines; i++ {
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K", i)
		}
		b.WriteString("\x1b8\x1b[r")
		fmt.Fprintf(&b, "\x1b[%d;1H\r\n", height)
		_, _ = io.WriteString(e.out, b.String())
		e.anchor.active = false
	}
	e.bottom, e.top = nil, nil
}

// New creates an editor without changing terminal mode or reading input.
func New(in *os.File, out io.Writer) *Editor {
	return &Editor{in: in, out: out, input: input{r: bufio.NewReader(in)}}
}

type historyEntry struct {
	text    string
	parts   []Part
	command bool
}

func (h historyEntry) draft() draft {
	if len(h.parts) != 0 {
		return newDraft(h.parts)
	}
	return newDraft([]Part{{Text: h.text}})
}

// Remember records a prompt for arrow-key recall and history search.
func (e *Editor) Remember(text string) { e.RememberRestoredPrompt(text, text) }

// RememberRestoredPrompt reconstructs a draft from stored text. Editable can
// escape slash commands when the prompt is recalled as ordinary text.
func (e *Editor) RememberRestoredPrompt(text, editable string) {
	entry := historyEntry{text: editable}
	if text = cleanText(text); foldsPaste(text) {
		entry.parts = []Part{{Paste: &text}}
	}
	e.remember(entry)
}

// RememberPrompt keeps the original input layout for in-session arrow recall.
// Images remain separate from prompt history.
func (e *Editor) RememberPrompt(text string, parts []Part) {
	entry := historyEntry{text: text}
	for _, part := range parts {
		if part.Image == nil {
			entry.parts = append(entry.parts, part)
		}
	}
	e.remember(entry)
}

// RememberCommand records a command for history search only.
func (e *Editor) RememberCommand(text string) { e.remember(historyEntry{text: text, command: true}) }

func (e *Editor) remember(entry historyEntry) {
	entry.text = cleanText(entry.text)
	if strings.TrimSpace(entry.text) == "" {
		return
	}
	if last := len(e.history) - 1; last >= 0 && e.history[last].text == entry.text && e.history[last].command == entry.command {
		e.history[last] = entry
		return
	}
	const limit = 500
	if len(e.history) == limit {
		copy(e.history, e.history[1:])
		e.history[len(e.history)-1] = entry
	} else {
		e.history = append(e.history, entry)
	}
}

// ResetHistory replaces recall history when switching sessions.
func (e *Editor) ResetHistory(texts []string, editText func(string) string) {
	e.history = nil
	for _, text := range texts {
		e.RememberRestoredPrompt(text, editText(text))
	}
}

// Read edits initial until Enter, Ctrl+C (ErrInterrupted), or EOF. Esc then
// Enter inserts a newline. Ctrl+G calls paste synchronously, only on request.
// The optional onError callback reports paste errors above the redrawn draft;
// if it writes to the terminal, it should end its message with a newline.
// Read restores terminal mode before returning. The caller owns any later
// streaming and its signal handling.
func (e *Editor) Read(initial []Part, paste func() (chat.Image, error), onError func(error)) (parts []Part, err error) {
	fd := int(e.in.Fd())
	e.input.fd = fd
	e.input.alt = false
	interactive := term.IsTerminal(fd)
	s := screen{out: e.out, fd: fd, bottom: e.bottom, top: e.top, anchor: &e.anchor, color: e.Color, placeholder: e.Placeholder, header: e.HeaderRows, composer: e.ComposerRows, restore: e.RestoreFrame, restoreRegion: e.RestoreRegion, paintOverlay: e.PaintOverlay, paintBody: e.PaintBody, frameInvalidation: e.FrameInvalidation, readingPlaceholder: e.ReadingPlaceholder}
	e.activeScreen = &s
	defer func() { e.activeScreen = nil }()
	if interactive {
		state, err := term.MakeRaw(fd)
		if err != nil {
			return nil, err
		}
		defer func() {
			_, disableErr := io.WriteString(e.out, "\x1b[?2004l")
			restoreErr := term.Restore(fd, state)
			if restoreErr != nil || disableErr != nil {
				err = errors.Join(err, restoreErr, disableErr)
			}
		}()
		if _, err := io.WriteString(e.out, "\x1b[?2004h"); err != nil {
			return nil, err
		}
		if e.ComposerRows > 0 {
			if _, err := io.WriteString(e.out, "\x1b[?25h\x1b[5 q"); err != nil {
				return nil, err
			}
		}
		// Streaming may have left the cursor in the body; start composing from
		// the first composer row.
		if e.ComposerRows > 0 {
			if row := e.RegionBottom(); row > 0 {
				if _, err := fmt.Fprintf(e.out, "\x1b[%d;1H", row+1); err != nil {
					return nil, err
				}
			}
		}
	} else if _, err := io.WriteString(e.out, prompt); err != nil {
		return nil, err
	}

	label := e.draftLabel
	d := newDraft(initial)
	h := len(e.history)
	var saved draft
	var search *historySearch
	chord := false
	browse := interactive && e.BrowserPolicy != nil && e.Transcript != nil
	var suggestions []Completion
	selected := 0
	previous, dismissed := "", ""
	report := func(err error) error {
		if onError == nil {
			return nil
		}
		if interactive {
			if err := s.clear(); err != nil {
				return err
			}
		}
		onError(err)
		return nil
	}
	var cut []cell
	cutTo := func(pos int) {
		start, end := min(pos, d.pos), max(pos, d.pos)
		if start != end {
			cut = slices.Clone(d.cells[start:end])
			d.deleteRange(start, end)
		}
	}

	for {
		current := ""
		canSuggest := e.Suggest != nil && search == nil && d.pos == len(d.cells) && d.plainSingleLine()
		if canSuggest {
			current = d.plainText()
		}
		if current != previous {
			selected = 0
			dismissed = ""
			previous = current
		}
		suggestions = nil
		if canSuggest && current != dismissed {
			suggestions = e.Suggest(current)
		}
		selected = min(selected, max(0, len(suggestions)-1))
		s.suggestions, s.selected = suggestions, selected
		if interactive {
			lead, view, pos := prompt, d.cells, d.pos
			if search != nil {
				lead = prompt + "(reverse search: " + singleLine(search.query) + ") "
				if search.match >= 0 {
					view = cellsFor(e.history[search.match].text)
					pos = len(view)
				}
			}
			if err := s.redraw(lead, view, pos, label); err != nil {
				return nil, err
			}
			e.PaintTop()
		}
		if interactive && e.OnIdle != nil && !e.input.ready(100) {
			if notice := e.OnIdle(); notice != "" {
				if err := s.clear(); err != nil {
					return nil, err
				}
				if _, err := fmt.Fprintln(e.out, notice); err != nil {
					return nil, err
				}
			}
			// Polling can change notification state even when no chat text is returned.
			if e.top != nil {
				e.PaintTop()
			}
			continue
		}
		k, text, err := e.input.next()
		if err != nil {
			if interactive {
				err = errors.Join(err, s.finish())
			}
			return nil, err
		}
		if k == 0x1b && e.wheelScrollInterrupted(k) {
			continue
		}
		if k != keyWheelUp && k != keyWheelDown && k != 0x1b {
			e.wheelSuppressedUntil = time.Time{}
		}
		if e.handleTranscriptMouse(k, text) {
			continue
		}
		// The mouse wheel always belongs to transcript scrolling, even while a
		// slash-command completion popup is visible. PageUp/PageDown still move
		// through the completion list in that state.
		if (k == keyWheelUp || k == keyWheelDown) && e.scrollChat(k) {
			continue
		}
		if len(suggestions) == 0 && e.scrollChat(k) {
			continue
		}
		if k == 3 { // Ctrl+C
			intErr := ErrInterrupted
			if len(d.cells) == 0 {
				intErr = ErrInterruptedEmpty
			}
			if interactive {
				return nil, errors.Join(intErr, s.finish())
			}
			return nil, intErr
		}
		if search != nil {
			switch k {
			case keyText, keyPaste, 8, 127, 18:
				search.update(k, text, e.history)
				continue
			case 0x1b, 7: // Esc or Ctrl+G cancels search without changing the draft.
				search = nil
				e.input.alt = false
				continue
			default:
				if search.match >= 0 {
					d.recall(e.history[search.match].text)
				}
				search = nil
				h = len(e.history)
				if k == '\r' || k == '\n' {
					continue // Accept the match for editing; a second Enter submits.
				}
			}
		}
		if k == '\t' && len(suggestions) == 0 && canSuggest && search == nil {
			suggestions = e.Suggest(current)
			dismissed = ""
		}
		if len(suggestions) > 0 {
			switch k {
			case keyPageUp:
				selected = max(0, selected-8)
				continue
			case keyPageDown:
				selected = min(len(suggestions)-1, selected+8)
				continue
			case keyWheelUp:
				selected = max(0, selected-3)
				continue
			case keyWheelDown:
				selected = min(len(suggestions)-1, selected+3)
				continue
			case keyUp:
				selected = (selected + len(suggestions) - 1) % len(suggestions)
				continue
			case keyDown:
				selected = (selected + 1) % len(suggestions)
				continue
			case 0x1b:
				dismissed = current
				e.input.alt = false
				continue
			case '\t', '\r', '\n':
				d.recall(suggestions[selected].Value)
				previous = suggestions[selected].Value
				dismissed = previous
				s.suggestions = nil
				if interactive {
					if err := s.redraw(prompt, d.cells, d.pos, label); err != nil {
						return nil, err
					}
				}
				if k == '\t' {
					continue
				}
			}
		}
		if chord {
			chord = false
			if k == 4 {
				d.dropNewest()
				h = len(e.history)
				continue
			}
			if k == 5 { // Ctrl+X then Ctrl+E expands the adjacent pasted block.
				d.expandPaste()
				h = len(e.history)
				continue
			}
		}
		chord = k == 24 // Ctrl+X
		if k != keyUp && k != keyDown && k != keyIgnore && k != 0x1b {
			h = len(e.history)
		}
		switch k {
		case 0x1b:
			if browse {
				chord = false
				e.input.alt = false
				if err := e.browseTranscript(fd); err != nil {
					return nil, errors.Join(err, s.finish())
				}
			}
		case '\r', '\n':
			parts := d.parts()
			transient := false
			if e.IsTransientCommand != nil && len(parts) == 1 && parts[0].Paste == nil && parts[0].File == nil && parts[0].Image == nil {
				transient = e.IsTransientCommand(parts[0].Text)
			}
			if transient {
				if err := s.clear(); err != nil {
					return nil, err
				}
				parts[0].Transient = true
				return parts, nil
			}
			if e.ChatOutput != nil {
				if err := s.clear(); err != nil {
					return nil, err
				}
				e.OnScroll(0)
				echo := screen{out: e.ChatOutput, color: e.Color}
				err = echo.submit(d.cells, label, false)
			} else {
				err = s.submit(d.cells, label, interactive)
			}
			return parts, err
		case keyText:
			if interactive && text == "@" && e.ReadFile != nil && d.atBoundary() {
				name, selected, pickErr := e.pickFile(&s)
				if pickErr != nil {
					return nil, errors.Join(pickErr, s.finish())
				}
				if !selected {
					d.insertText("@" + name)
					continue
				}
				part, readErr := e.ReadFile(name)
				if readErr != nil {
					d.insertText("@" + name)
					if err := report(readErr); err != nil {
						return nil, err
					}
				} else {
					d.seq++
					d.cells = slices.Insert(d.cells, d.pos, cell{Part: part, seq: d.seq})
					d.pos++
				}
				continue
			}
			d.insertText(text)
		case keyPaste:
			d.insertPaste(text)
		case '\t':
			if e.Complete != nil && d.plainSingleLine() {
				cur := d.plainText()
				if rep, candidates := e.Complete(cur); rep != "" {
					d.recall(rep)
					h = len(e.history)
					continue
				} else if interactive && len(candidates) > 1 {
					if err := s.clear(); err != nil {
						return nil, err
					}
					idx, selErr := e.Select("Complete", candidates)
					if e.RestoreFrame != nil {
						e.RestoreFrame()
					}
					if selErr == nil && idx >= 0 && idx < len(candidates) {
						choice := candidates[idx]
						if left, _, ok := strings.Cut(choice, " · "); ok {
							choice = left
						} else if left, _, ok := strings.Cut(choice, "  "); ok {
							choice = left
						}
						d.recall(strings.TrimSpace(choice))
						h = len(e.history)
					}
					continue
				}
			}
			d.insertText("\t")
		case keyNewline, keyFollowUp:
			d.insertText("\n")
		case keyLeft, 2:
			d.pos = max(0, d.pos-1)
		case keyRight, 6:
			d.pos = min(len(d.cells), d.pos+1)
		case keyHome, 1:
			d.lineStart()
		case keyEnd, 5:
			d.lineEnd()
		case keyWordLeft:
			d.pos = d.wordBoundary(-1)
		case keyWordRight:
			d.pos = d.wordBoundary(1)
		case 23: // Ctrl+W
			cutTo(d.wordBoundary(-1))
		case keyDeleteWordRight:
			cutTo(d.wordBoundary(1))
		case 21, 11: // Ctrl+U, Ctrl+K
			original := d.pos
			if k == 21 {
				d.lineStart()
			} else {
				d.lineEnd()
			}
			target := d.pos
			d.pos = original
			cutTo(target)
		case 25: // Ctrl+Y
			for _, c := range cut {
				if c.atomic() {
					d.seq++
					c.seq = d.seq
					d.cells = slices.Insert(d.cells, d.pos, c)
					d.pos++
				} else {
					d.insertText(c.Text)
				}
			}
		case 8, 127:
			d.remove(d.pos - 1)
		case 4: // Ctrl+D deletes forward, or exits at an empty prompt.
			if len(d.cells) == 0 {
				if interactive {
					return nil, errors.Join(io.EOF, s.finish())
				}
				return nil, io.EOF
			}
			d.remove(d.pos)
		case keyDelete:
			d.remove(d.pos)
		case keyUp:
			previous := h - 1
			for previous >= 0 && e.history[previous].command {
				previous--
			}
			if previous >= 0 {
				if h == len(e.history) {
					saved = d
					saved.cells = slices.Clone(d.cells)
				}
				h = previous
				d.recallDraft(e.history[h].draft())
			}
		case keyDown:
			if h < len(e.history) {
				h++
				for h < len(e.history) && e.history[h].command {
					h++
				}
				if h == len(e.history) {
					d = saved
				} else {
					d.recallDraft(e.history[h].draft())
				}
			}
		case 15, 20: // Ctrl+O toggles tool output; Ctrl+T cycles reasoning mode.
			if e.OnHotkey != nil {
				if status, handled := e.OnHotkey(byte(k)); handled {
					if interactive {
						if err := s.clear(); err != nil {
							return nil, err
						}
						if status != "" {
							if e.Color {
								fmt.Fprintf(e.out, "\r\x1b[2K\x1b[%sm%s\x1b[39m\r\n", theme.Current().Muted, singleLine(status))
							} else {
								fmt.Fprintf(e.out, "\r\x1b[2K%s\r\n", singleLine(status))
							}
						}
					}
					continue
				}
			}
		case 18: // Ctrl+R
			search = &historySearch{match: len(e.history) - 1}
		case keyPasteTooLarge:
			if err := report(errors.New("text paste exceeds 16 MiB")); err != nil {
				return nil, err
			}
		case 7: // Ctrl+G
			if paste != nil {
				img, err := paste()
				if err != nil {
					if err := report(err); err != nil {
						return nil, err
					}
				} else {
					d.seq++
					d.cells = slices.Insert(d.cells, d.pos, cell{Part: Part{Image: &img}, seq: d.seq})
					d.pos++
				}
			}
		}
	}
}

type historySearch struct {
	query string
	match int
}

func (s *historySearch) update(k key, text string, history []historyEntry) {
	from := len(history) - 1
	switch k {
	case keyText, keyPaste:
		s.query += text
	case 8, 127:
		if c := cellsFor(s.query); len(c) > 0 {
			s.query = s.query[:len(s.query)-len(c[len(c)-1].Text)]
		}
	case 18:
		from = s.match - 1
	}
	for i := from; i >= 0; i-- {
		if strings.Contains(history[i].text, s.query) {
			s.match = i
			return
		}
	}
	if k != 18 {
		s.match = -1
	}
}

func (e *Editor) draftLabel(c cell) string {
	if c.File != nil {
		name := singleLine(c.File.Name)
		if utf8.RuneCountInString(name) > 32 {
			name = "…" + string([]rune(name)[utf8.RuneCountInString(name)-31:])
		}
		return fmt.Sprintf("[@%s]", name)
	}
	if c.Paste != nil {
		text := *c.Paste
		lines := pasteLines(text)
		chars := utf8.RuneCountInString(text)
		if e.PasteLabel != nil {
			if label := singleLine(e.PasteLabel(c.seq, lines, chars)); label != "" {
				return label
			}
		}
		if lines > 1 {
			return fmt.Sprintf("[Pasted #%d · +%d lines]", c.seq, lines-1)
		}
		return fmt.Sprintf("[Pasted #%d · %d chars]", c.seq, chars)
	}
	if e.ImageLabel != nil {
		if text := singleLine(e.ImageLabel(*c.Image)); text != "" {
			return text
		}
	}
	return fmt.Sprintf("[Image #%d]", c.seq)
}
