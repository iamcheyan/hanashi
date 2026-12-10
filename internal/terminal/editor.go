// Package terminal provides a reusable multiline chat draft editor for Unix terminals.
package terminal

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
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
	Text  string
	Image *chat.Image
	Paste *string
	File  *FilePart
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
	// VimMode enables a small Vim-style normal/insert mode for the prompt.
	VimMode bool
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
	// OnHotkey optionally handles Ctrl+T (20) live mode cycling
	// without clearing the current draft.
	OnHotkey func(key byte) (status string, handled bool)
	// Color enables subtle ANSI styling on interactive prompts and selectors.
	Color bool
	// Placeholder is faint hint text displayed when the interactive draft is empty.
	Placeholder string

	in      *os.File
	out     io.Writer
	input   input
	history []historyEntry
	bottom  func(int) []string
	anchor  bottomAnchor
}

// SetBottom draws lines fixed to the bottom of the terminal while Read is active.
// Pass nil to stop. ReleaseBottom clears the scroll region on the way out.
func (e *Editor) SetBottom(lines func(int) []string) {
	e.bottom = lines
}

// PaintBottom draws the footer immediately, including before the first Read.
func (e *Editor) PaintBottom() {
	if e.bottom == nil || e.in == nil || !term.IsTerminal(int(e.in.Fd())) {
		return
	}
	s := screen{out: e.out, fd: int(e.in.Fd()), bottom: e.bottom, anchor: &e.anchor}
	width, height, err := term.GetSize(s.fd)
	if err != nil || width == 0 || height == 0 {
		width, height = 80, 24
	}
	s.reserve(width, height)
}

// ReleaseBottom restores the full terminal scroll region.
func (e *Editor) ReleaseBottom() {
	if e.anchor.active {
		height := e.anchor.height
		if height < 1 {
			height = 1
		}
		fmt.Fprintf(e.out, "\x1b[r\x1b[%d;1H\r\n", height)
		e.anchor.active = false
	}
	e.bottom = nil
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
	s := screen{out: e.out, fd: fd, bottom: e.bottom, anchor: &e.anchor, color: e.Color, placeholder: e.Placeholder}
	if interactive {
		state, err := term.MakeRaw(fd)
		if err != nil {
			return nil, err
		}
		defer func() {
			reset := "\x1b[?2004l"
			if s.cursorStyle != 0 {
				reset = "\x1b[0 q" + reset
			}
			_, disableErr := io.WriteString(e.out, reset)
			restoreErr := term.Restore(fd, state)
			if restoreErr != nil || disableErr != nil {
				err = errors.Join(err, restoreErr, disableErr)
			}
		}()
		if _, err := io.WriteString(e.out, "\x1b[?2004h"); err != nil {
			return nil, err
		}
	} else if _, err := io.WriteString(e.out, prompt); err != nil {
		return nil, err
	}

	label := func(c cell) string {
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
	d := newDraft(initial)
	h := len(e.history)
	var saved draft
	var search *historySearch
	chord := false
	normal := false
	preferredColumn := -1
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
		canSuggest := e.Suggest != nil && !normal && search == nil && d.pos == len(d.cells) && d.plainSingleLine()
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
			if e.VimMode && normal {
				lead = vimPrompt
			}
			if e.VimMode {
				if normal {
					s.cursorStyle = 2
				} else {
					s.cursorStyle = 6
				}
			}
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
		}
		k, text, err := e.input.next()
		if err != nil {
			if interactive {
				err = errors.Join(err, s.finish())
			}
			return nil, err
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
		if normal {
			step := 0
			paging := k == 2 || k == 6 || k == keyPageUp || k == keyPageDown
			switch {
			case k == 2 || k == keyPageUp: // Ctrl+B
				step = -1
			case k == 6 || k == keyPageDown: // Ctrl+F
				step = 1
			case k == keyUp || (k == keyText && text == "k"):
				step = -1
			case k == keyDown || (k == keyText && text == "j"):
				step = 1
			}
			if step != 0 {
				width, height := terminalSize(fd)
				if paging {
					if s.anchor.active {
						height -= s.anchor.lines
					}
					step *= max(1, height-2)
				}
				d.moveVisual(width, step, &preferredColumn, label)
				continue
			}
			preferredColumn = -1
			switch k {
			case 0x1b:
				e.input.alt = false
				normal = false
			case '\r', '\n':
				return d.parts(), s.submit(d.cells, label, interactive)
			case keyLeft:
				d.vimHorizontal(-1)
			case keyRight:
				d.vimHorizontal(1)
			case keyText:
				switch text {
				case "i":
					normal = false
				case "a":
					if d.pos < len(d.cells) && d.cells[d.pos].Text != "\n" {
						d.pos++
					}
					normal = false
				case "A":
					d.lineEnd()
					normal = false
				case "I":
					d.lineStart()
					for d.pos < len(d.cells) && (d.cells[d.pos].Text == " " || d.cells[d.pos].Text == "\t") {
						d.pos++
					}
					normal = false
				case "h":
					d.vimHorizontal(-1)
				case "l":
					d.vimHorizontal(1)
				case "w":
					d.pos = d.nextWord()
				case "b":
					d.pos = d.wordBoundary(-1)
				case "0":
					d.lineStart()
				case "$":
					d.lineEnd()
					if d.pos > 0 && d.cells[d.pos-1].Text != "\n" {
						d.pos--
					}
				case "x":
					if d.pos < len(d.cells) && d.cells[d.pos].Text != "\n" {
						d.remove(d.pos)
					}
				}
			}
			continue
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
			if e.VimMode {
				normal = true
				d.vimHorizontal(-1)
				chord = false
				e.input.alt = false
			}
		case '\r', '\n':
			err = s.submit(d.cells, label, interactive)
			return d.parts(), err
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
		case keyNewline:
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
		case 20: // Ctrl+T cycles reasoning mode
			if e.OnHotkey != nil {
				if status, handled := e.OnHotkey(byte(k)); handled {
					if interactive {
						if err := s.clear(); err != nil {
							return nil, err
						}
						if status != "" {
							if e.Color {
								fmt.Fprintf(e.out, "\r\x1b[2K\x1b[90m%s\x1b[39m\r\n", singleLine(status))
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
