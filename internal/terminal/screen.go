package terminal

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	"github.com/iamcheyan/hoshi/internal/theme"
	"github.com/rivo/uniseg"
	"golang.org/x/term"
)

// PromptPrefix and ChatIndent share the same terminal width so that the
// prompt, generation status, and reply have a common text column.
const (
	PromptPrefix = "› "
	ChatIndent   = "  "
	prompt       = PromptPrefix
)

type screen struct {
	out                                          io.Writer
	fd                                           int
	rows                                         int
	row, col                                     int
	bottom                                       func(int) []string
	top                                          func(int) []string
	anchor                                       *bottomAnchor
	color                                        bool
	placeholder                                  string
	readingPlaceholder                           string
	reading                                      bool
	suggestions                                  []Completion
	selected                                     int
	menuRows                                     int
	popupTop, popupLeft, popupWidth, popupHeight int
	popupScroll                                  int
	popupRows                                    []string
	composerRows                                 []string
	frameInvalidation                            uint64
	lastWidth, lastHeight                        int
	restore                                      func()
	restoreRegion                                func(top, left, width, height int)
	paintOverlay                                 func(top, left int, rows []string)
	paintBody                                    func()
	// header and composer reserve rows outside the scrolling body: the header
	// sits on top and the composer above the footer. Zero keeps inline mode.
	header   int
	composer int
}

// bottomAnchor remembers the scroll region so the footer stays under the transcript.
type bottomAnchor struct {
	width, height, lines, topLines int
	composer                       int
	active                         bool
}

func terminalSize(fd int) (width, height int) {
	width, height, err := term.GetSize(fd)
	if err != nil || width < 1 || height < 1 {
		return 80, 24
	}
	return width, height
}

// BodyBottomRow reports the last scrolling-body row for the active region.
func (s *screen) BodyBottomRow() int {
	if s.anchor == nil || !s.anchor.active {
		return 0
	}
	return s.anchor.height - s.anchor.lines - s.anchor.composer
}

func (s *screen) reserveSize() {
	width, height := terminalSize(s.fd)
	s.reserve(width, height)
}

func (s *screen) redraw(lead string, cells []cell, cursor int, label func(cell) string) error {
	if s.frameInvalidation != 0 {
		s.composerRows = nil
		s.popupRows = nil
		s.popupHeight = 0
		s.frameInvalidation = 0
	}
	pal := theme.Current()
	width, height := terminalSize(s.fd)
	if s.lastWidth != 0 && (s.lastWidth != width || s.lastHeight != height) {
		s.composerRows = nil
		s.popupRows = nil
		s.popupHeight = 0
	}
	s.lastWidth, s.lastHeight = width, height
	fullscreen := s.composer > 0
	popup := fullscreen && len(s.suggestions) > 0
	// The old completion card covers body cells. Restore that area before
	// repainting the draft when the card closes, rather than erasing to EOL.
	if !popup && s.popupHeight > 0 {
		if err := s.clearPopup(); err != nil {
			return err
		}
	}
	draftRows, _, _ := layout(lead, cells, cursor, width, label)
	if fullscreen {
		s.composer = max(1, min(6, len(draftRows)))
	}
	terminalHeight := height
	if s.anchor != nil && !s.anchor.active && s.fd < 0 {
		height = 30
		width = 100
	}
	oldComposer := 0
	if s.anchor != nil {
		oldComposer = s.anchor.composer
	}
	height = s.reserve(width, height)
	if fullscreen && s.anchor != nil && oldComposer != s.anchor.composer && s.paintBody != nil {
		s.paintBody()
	}
	rows, row, col := layout(lead, cells, cursor, width, label)
	// Keep the editing cursor visible when the draft exceeds a pane's height.
	editorHeight := max(1, height)
	start := max(0, row-editorHeight+1)
	rows, row = rows[start:min(start+editorHeight, len(rows))], row-start
	var menu []string
	menuStart := 0
	menuEnd := len(s.suggestions)
	if !popup {
		menuEnd = min(len(s.suggestions), 5)
		menuStart = max(0, min(s.selected-menuEnd+1, len(s.suggestions)-menuEnd))
		menuEnd += menuStart
	}
	for i := menuStart; i < menuEnd; i++ {
		prefix := "  "
		if i == s.selected {
			prefix = "→ "
		}
		line := truncatePlain(prefix+singleLine(s.suggestions[i].Label), max(1, width-1))
		if popup && s.color && pal.MenuBG != "" {
			fg, bg := pal.MenuFG, pal.MenuBG
			if i == s.selected {
				fg, bg = pal.MenuSelectedFG, pal.MenuSelectedBG
			}
			line = "\x1b[" + fg + ";" + bg + "m" + line + strings.Repeat(" ", max(0, width-1-visibleWidth(line))) + "\x1b[0m"
		} else if s.color && i == s.selected {
			line = "\x1b[" + pal.Info + "m" + line + "\x1b[39m"
		}
		menu = append(menu, line)
	}
	if !popup {
		rows = append(rows, menu...)
	}
	var b strings.Builder
	if s.composer > 0 && s.anchor != nil && s.anchor.active {
		s.rows, s.row = 0, 0
	} else {
		b.WriteByte('\r')
		moveUp(&b, min(s.row, height-1))
	}
	newComposerRows := make([]string, s.composer)
	composerTop := 0
	if fullscreen && s.anchor != nil && s.anchor.active {
		composerTop = s.anchor.height - s.anchor.lines - s.anchor.composer + 1
	}
	if fullscreen && composerTop > 0 {
		for i := 0; i < s.composer; i++ {
			line := ""
			if i < len(rows) {
				line = rows[i]
			}
			if i == 0 && start == 0 && len(cells) == 0 && lead == prompt && s.placeholder != "" && width > 4 {
				placeholder := s.placeholder
				if s.reading && s.readingPlaceholder != "" {
					placeholder = s.readingPlaceholder
				}
				ph := truncatePlain(placeholder, width-3)
				if s.color {
					line += "\x1b[" + theme.Current().Muted + "m" + ph + "\x1b[39m"
				} else {
					line += ph
				}
			}
			newComposerRows[i] = line
			if i < len(s.composerRows) && s.composerRows[i] == line {
				continue
			}
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K", composerTop+i)
			if i < len(rows) {
				rendered := rows[i]
				if i == 0 && start == 0 && s.color && lead == prompt && strings.HasPrefix(rendered, prompt) {
					promptText := prompt
					if s.reading {
						promptText = "‹ "
					}
					rendered = "\x1b[" + pal.Prompt + "m" + promptText + "\x1b[0m" + rendered[len(prompt):]
				}
				b.WriteString(rendered)
				if i == 0 && start == 0 && len(cells) == 0 && lead == prompt && s.placeholder != "" && width > 4 {
					ph := truncatePlain(s.placeholder, width-3)
					if s.color {
						b.WriteString("\x1b[" + theme.Current().Muted + "m" + ph + "\x1b[39m")
					} else {
						b.WriteString(ph)
					}
				}
			}
		}
		fmt.Fprintf(&b, "\x1b[%d;1H", composerTop+row)
		if col > 0 {
			fmt.Fprintf(&b, "\x1b[%dC", col)
		}
	} else {
		for i := range max(len(rows), min(s.rows, height)) {
			if i > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString("\x1b[2K")
			if i < len(rows) {
				line := rows[i]
				if i == 0 && start == 0 && s.color && lead == prompt && strings.HasPrefix(line, prompt) {
					promptText := prompt
					if s.reading {
						promptText = "‹ "
					}
					line = "\x1b[" + pal.Prompt + "m" + promptText + "\x1b[0m" + line[len(prompt):]
				}
				b.WriteString(line)
				if i == 0 && start == 0 && len(cells) == 0 && lead == prompt && s.placeholder != "" && width > 4 {
					placeholder := s.placeholder
					if s.reading && s.readingPlaceholder != "" {
						placeholder = s.readingPlaceholder
					}
					ph := truncatePlain(placeholder, width-3)
					if s.color {
						b.WriteString("\x1b[" + theme.Current().Muted + "m" + ph + "\x1b[39m")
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
	}
	_, err := io.WriteString(s.out, b.String())
	s.composerRows = newComposerRows
	s.rows, s.row, s.col, s.menuRows = len(rows), row, col, len(menu)

	if popup {
		_, terminalHeight = terminalSize(s.fd)
		if s.anchor != nil && s.anchor.active {
			terminalHeight = s.anchor.height
		}
		err = errors.Join(err, s.drawPopup(menu, width, terminalHeight))
	} else {
		err = errors.Join(err, s.clearPopup())
	}
	return err
}

func (s *screen) clearPopup() error {
	if s.popupHeight == 0 {
		return nil
	}
	var err error
	if s.restoreRegion != nil {
		s.restoreRegion(s.popupTop, s.popupLeft, s.popupWidth, s.popupHeight)
	} else {
		var b strings.Builder
		b.WriteString("\x1b7")
		for row := s.popupTop; row < s.popupTop+s.popupHeight; row++ {
			fmt.Fprintf(&b, "\x1b[%d;%dH%s%s\x1b[0m", row, s.popupLeft, themeBackgroundSeq(), strings.Repeat(" ", s.popupWidth))
		}
		b.WriteString("\x1b8")
		_, err = io.WriteString(s.out, b.String())
	}
	s.popupTop, s.popupLeft, s.popupWidth, s.popupHeight, s.popupScroll = 0, 0, 0, 0, 0
	s.popupRows = nil
	if s.restoreRegion == nil && s.restore != nil {
		s.restore()
	}
	return err
}

func (s *screen) drawPopup(_ []string, width, height int) error {
	if len(s.suggestions) == 0 {
		return s.clearPopup()
	}
	maxWidth := min(72, width-2)
	if maxWidth < 16 {
		return s.clearPopup()
	}
	contentWidth := 0
	for _, item := range s.suggestions {
		contentWidth = max(contentWidth, visibleWidth(singleLine(item.Label)))
	}
	popupWidth := min(maxWidth, max(32, contentWidth+4))
	available := height - s.anchorFooterRows() - s.composer - 3
	if s.anchor != nil && s.anchor.active {
		available = s.anchor.height - s.anchor.lines - s.anchor.composer - 3
	}
	maxRows := min(10, max(1, available))
	contentHeight := min(len(s.suggestions), maxRows)
	popupHeight := contentHeight + 2
	left := max(1, min(width-popupWidth+1, 2))
	composerTop := height - s.anchorFooterRows() - s.composer + 1
	if s.anchor != nil && s.anchor.active {
		composerTop = s.anchor.height - s.anchor.lines - s.anchor.composer + 1
	}
	top := max(1, composerTop-popupHeight)
	if top+popupHeight > composerTop {
		popupHeight = max(1, composerTop-top)
		contentHeight = max(0, popupHeight-2)
	}
	if contentHeight < 1 {
		return s.clearPopup()
	}
	if s.selected < s.popupScroll {
		s.popupScroll = s.selected
	}
	if s.selected >= s.popupScroll+contentHeight {
		s.popupScroll = s.selected - contentHeight + 1
	}
	maxScroll := max(0, len(s.suggestions)-contentHeight)
	if s.popupScroll > maxScroll {
		s.popupScroll = maxScroll
	}
	pal := theme.Current()
	geometryChanged := s.popupHeight > 0 && (s.popupTop != top || s.popupLeft != left || s.popupWidth != popupWidth || s.popupHeight != popupHeight)
	frameRestored := false
	if geometryChanged && s.restoreRegion != nil {
		s.restoreRegion(s.popupTop, s.popupLeft, s.popupWidth, s.popupHeight)
		frameRestored = true
	} else if geometryChanged && s.restore != nil {
		// A resized popup used to blank its old full terminal rows. Repaint the
		// owning frame, then put the current draft back before drawing the card.
		composerRows := slices.Clone(s.composerRows)
		cursorRow, cursorCol := s.row, s.col
		s.restore()
		s.restoreComposer(composerRows, cursorRow, cursorCol, height)
		frameRestored = true
	}
	var b strings.Builder
	b.WriteString("\x1b7")
	if geometryChanged && !frameRestored {
		for r := s.popupTop; r < s.popupTop+s.popupHeight; r++ {
			fmt.Fprintf(&b, "\x1b[%d;%dH%s%s\x1b[0m", r, s.popupLeft, themeBackgroundSeq(), strings.Repeat(" ", s.popupWidth))
		}
	}
	newRows := make([]string, popupHeight)
	bg := pal.MenuBG
	fg := pal.MenuFG
	if bg == "" {
		bg = "48;2;24;24;24"
	}
	if fg == "" {
		fg = "37"
	}
	border := "\x1b[" + fg + ";" + bg + "m"
	newRows[0] = border + "╭" + strings.Repeat("─", popupWidth-2) + "╮\x1b[0m"
	for i := 0; i < contentHeight; i++ {
		idx := s.popupScroll + i
		text := ""
		if idx < len(s.suggestions) {
			mark := "  "
			if idx == s.selected {
				mark = "› "
			}
			text = truncatePlain(mark+singleLine(s.suggestions[idx].Label), popupWidth-4)
		}
		fill := popupWidth - 2 - visibleWidth(text)
		style := border
		if idx == s.selected {
			selectedFG, selectedBG := pal.MenuSelectedFG, pal.MenuSelectedBG
			if selectedFG == "" {
				selectedFG = "30"
			}
			if selectedBG == "" {
				selectedBG = "47"
			}
			style = "\x1b[" + selectedFG + ";" + selectedBG + "m"
		}
		newRows[i+1] = style + "│" + text + strings.Repeat(" ", max(0, fill)) + border + "│\x1b[0m"
	}
	if len(s.suggestions) > contentHeight {
		thumb := max(1, contentHeight*contentHeight/len(s.suggestions))
		track := contentHeight - thumb
		pos := 0
		if track > 0 && len(s.suggestions) > 1 {
			// Anchor the thumb to the selected item, with exact endpoints: the
			// first completion is at the top and the last is at the bottom.
			pos = (track*s.selected + (len(s.suggestions)-1)/2) / (len(s.suggestions) - 1)
		}
		// Draw a full-cell thumb centered on the thin right border.
		thumbStyle := "\x1b[1;" + fg + ";" + bg + "m"
		for row := pos; row < pos+thumb; row++ {
			index := 1 + row
			newRows[index] = strings.TrimSuffix(newRows[index], "│\x1b[0m") + thumbStyle + "█\x1b[0m"
		}
	}
	newRows[popupHeight-1] = border + "╰" + strings.Repeat("─", popupWidth-2) + "╯\x1b[0m"
	if s.paintOverlay != nil {
		// Compose with the underlying rows before writing. Directly placing a
		// card over half of a wide glyph lets terminals erase the other half
		// using their default background, leaving black cells outside the card.
		s.paintOverlay(top, left, newRows)
		s.popupRows = newRows
		s.popupTop, s.popupLeft, s.popupWidth, s.popupHeight = top, left, popupWidth, popupHeight
		return nil
	}
	for i, row := range newRows {
		if geometryChanged || i >= len(s.popupRows) || s.popupRows[i] != row || s.popupTop != top || s.popupLeft != left || s.popupWidth != popupWidth {
			fmt.Fprintf(&b, "\x1b[%d;%dH%s", top+i, left, row)
		}
	}
	b.WriteString("\x1b[0m\x1b8")
	_, err := io.WriteString(s.out, b.String())
	s.popupRows = newRows
	s.popupTop, s.popupLeft, s.popupWidth, s.popupHeight = top, left, popupWidth, popupHeight
	return err
}

func (s *screen) restoreComposer(rows []string, row, col, height int) {
	if s.composer <= 0 || len(rows) == 0 {
		return
	}
	top := height - s.anchorFooterRows() - s.composer + 1
	if s.anchor != nil && s.anchor.active {
		top = s.anchor.height - s.anchor.lines - s.anchor.composer + 1
	}
	var frame strings.Builder
	for i := 0; i < min(s.composer, len(rows)); i++ {
		fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K%s", top+i, rows[i])
	}
	fmt.Fprintf(&frame, "\x1b[%d;1H", top+min(max(0, row), s.composer-1))
	if col > 0 {
		fmt.Fprintf(&frame, "\x1b[%dC", col)
	}
	_, _ = io.WriteString(s.out, frame.String())
	s.composerRows = slices.Clone(rows)
}

func (s *screen) anchorFooterRows() int {
	if s.anchor != nil && s.anchor.active {
		return s.anchor.lines
	}
	return 0
}

// reserve pins up to three header rows and the footer around the scroll pane.
// Reserve the same number of header rows even when the callback is temporarily
// empty, so asynchronous notification changes never move the editing cursor.
func (s *screen) reserve(width, height int) int {
	if s.anchor == nil || height < 1 || width < 1 {
		return height
	}
	var footer []string
	if s.bottom != nil {
		footer = s.bottom(width)
	}
	n := len(footer)
	if n > height-2 {
		n, footer = 0, nil
	}
	t, c := s.header, s.composer
	if t < 0 {
		t = 0
	}
	if c < 0 || t+c+n >= height {
		c = 0
	}
	if n == 0 && c == 0 {
		if s.anchor.active {
			_, _ = io.WriteString(s.out, "\x1b[r")
			s.anchor.active = false
		}
		return height
	}
	top, bottom := t+1, height-n-c
	if bottom < top {
		bottom = top
	}
	changed := !s.anchor.active || s.anchor.width != width || s.anchor.height != height ||
		s.anchor.lines != n || s.anchor.topLines != t || s.anchor.composer != c
	var b strings.Builder
	if changed {
		fmt.Fprintf(&b, "\x1b[%d;%dr\x1b[%d;1H", top, bottom, bottom)
		s.rows, s.row = 0, 0
		s.anchor.width, s.anchor.height, s.anchor.lines, s.anchor.topLines = width, height, n, t
		s.anchor.composer = c
		s.anchor.active = true
	} else {
		b.WriteString("\x1b7")
	}
	for i, line := range footer {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", height-n+1+i, line)
	}
	// Composer rows sit between the body and the footer; park the cursor on the
	// first composer row so relative editor drawing starts from a known place.
	cursorRow := bottom
	if c > 0 {
		cursorRow = bottom + 1
	}
	if changed {
		fmt.Fprintf(&b, "\x1b[%d;1H", cursorRow)
	} else {
		b.WriteString("\x1b8")
	}
	_, _ = io.WriteString(s.out, b.String())
	if c > 0 {
		return c
	}
	return height - n - t
}

// A notification is data, not terminal control. Strip escape/control bytes
// before truncating to avoid writing into the scroll pane or wrapping rows.
func safeTopLine(line string, width int) string {
	return truncatePlain(singleLine(stripTerminalControls(line)), max(0, width-1))
}

func appendTopOverlay(frame *strings.Builder, lines []string, width, height int) {
	pal := theme.Current()
	for i, raw := range lines {
		row := i + 1
		if row > height {
			break
		}
		text := " " + safeTopLine(raw, max(0, width-2)) + " "
		column := max(1, width-visibleWidth(text)+1)
		fmt.Fprintf(frame, "\x1b[%d;%dH\x1b[%sm\x1b[%sm%s\x1b[0m", row, column, pal.NoticeBG, pal.NoticeFG, text)
	}
}

func stripTerminalControls(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] == '\x1b' {
			i++
			if i < len(line) && line[i] == '[' {
				i++
				for i < len(line) && (line[i] < '@' || line[i] > '~') {
					i++
				}
				if i < len(line) {
					i++
				}
			} else if i < len(line) {
				i++
			}
			continue
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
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

	pal := theme.Current()
	var b strings.Builder
	if interactive {
		if s.color {
			b.WriteString("\x1b[" + pal.Prompt + "m" + prompt + "\x1b[0m")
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
		if i == cursor {
			if x == width && (i == len(cells) || cells[i].Text != "\n") {
				newline()
			}
			row, col = len(rows), min(x, width-1)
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
