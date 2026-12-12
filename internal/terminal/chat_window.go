package terminal

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
)

// ChatWindow owns the document, live reply and viewport independently of the
// terminal cursor. Only Paint writes terminal controls; document writes never do.
type ChatWindow struct {
	Title                                                      func(int) string
	StatusText                                                 func(remainingRows int) string
	mu                                                         sync.Mutex
	out                                                        io.Writer
	region                                                     func() (int, int, int)
	entries                                                    []chatEntry
	toolCards                                                  map[string]*ToolCard
	toolsExpanded                                              bool
	pendingScrollLines                                         int
	pendingScrollTimer                                         *time.Timer
	pendingScrollEpoch                                         uint64
	partial                                                    string
	pending                                                    string
	live                                                       []string
	offset                                                     int
	reading                                                    bool
	previous                                                   []string
	lastTop, lastWidth                                         int
	selecting                                                  bool
	selectionViewport                                          []string
	selectionRow1, selectionCol1, selectionRow2, selectionCol2 int
}

type chatEntry struct {
	text string
	tool *ToolCard
}

// ToolCard is a live tool execution shown in the transcript. Full output stays
// available to the conversation; Expanded only controls its terminal preview.
type ToolCard struct {
	ID, Title, Arguments, Output string
	PreviewLines                 int
	PreviewTail                  bool
	StartedAt                    time.Time
	Duration                     time.Duration
	Done, Failed                 bool
}

func (v *ChatWindow) SelectScreenRange(active bool, row1, col1, row2, col2 int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	width, top, bottom := v.region()
	if width < 2 || bottom < top {
		return
	}
	if active && !v.selecting {
		v.selectionViewport = append([]string(nil), v.previous...)
	}
	v.selecting = active
	v.selectionRow1, v.selectionCol1 = row1-(top-1), col1
	v.selectionRow2, v.selectionCol2 = row2-(top-1), col2
	_ = v.paintLocked()
}

func NewChatWindow(out io.Writer, region func() (int, int, int)) *ChatWindow {
	return &ChatWindow{out: out, region: region}
}

// ScreenRows returns exactly the visible text, including the live response.
func (v *ChatWindow) ScreenRows() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.previous...)
}

func (v *ChatWindow) Write(p []byte) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	// Output is data, not a cursor script. Retain SGR styling, discard other
	// control sequences; CR and erase-line implement transient progress lines.
	s := v.pending + string(p)
	v.pending = ""
	for len(s) > 0 {
		switch s[0] {
		case '\x1b':
			if len(s) > 1 && s[1] == ']' {
				end := strings.IndexByte(s, '\a')
				terminator := 1
				if st := strings.Index(s, "\x1b\\"); st >= 0 && (end < 0 || st < end) {
					end, terminator = st, 2
				}
				if end < 0 {
					v.pending = s
					s = ""
					continue
				}
				s = s[end+terminator:]
			} else if len(s) > 1 && s[1] == '[' {
				end := 2
				for end < len(s) && (s[end] < 0x40 || s[end] > 0x7e) {
					end++
				}
				if end == len(s) {
					v.pending = s
					s = ""
					continue
				}
				if s[end] == 'm' {
					v.partial += s[:end+1]
				}
				if s[end] == 'K' {
					v.partial = ""
				}
				s = s[end+1:]
			} else if len(s) > 1 {
				s = s[2:]
			} else {
				v.pending = s
				s = ""
			}
		case '\r':
			v.partial = ""
			s = s[1:]
		case '\n':
			line := v.partial
			v.entries = append(v.entries, chatEntry{text: line})
			v.partial = ""
			s = s[1:]
			if v.offset > 0 {
				width, _, _ := v.region()
				v.offset += len(strings.Split(ansi.Hardwrap(line, max(1, width-1), true), "\n"))
			}
		case '\a', '\b':
			s = s[1:]
		default:
			end := strings.IndexAny(s, "\x1b\r\n\a\b")
			if end < 0 {
				end = len(s)
			}
			v.partial += s[:end]
			s = s[end:]
		}
	}
	return len(p), v.paintLocked()
}

// StartToolCard appends one live execution card in call order.
func (v *ChatWindow) StartToolCard(id, title, args string, previewLines int, previewTail bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.toolCards == nil {
		v.toolCards = make(map[string]*ToolCard)
	}
	if v.partial != "" {
		v.entries = append(v.entries, chatEntry{text: v.partial})
		v.partial = ""
	}
	if previewLines < 1 {
		previewLines = 10
	}
	card := &ToolCard{ID: id, Title: title, Arguments: args, PreviewLines: previewLines, PreviewTail: previewTail, StartedAt: time.Now()}
	v.entries = append(v.entries, chatEntry{tool: card})
	v.toolCards[id] = card
	_ = v.paintLocked()
}

// UpdateToolCard replaces a card's live preview or final result by call ID.
func (v *ChatWindow) UpdateToolCard(id, output string, duration time.Duration, failed, done bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	card := v.toolCards[id]
	if card == nil {
		return
	}
	card.Output = ansi.Strip(output)
	card.Duration, card.Failed, card.Done = duration, failed, done
	_ = v.paintLocked()
}

// SetToolsExpanded matches Pi's global app.tools.expand toggle.
func (v *ChatWindow) SetToolsExpanded(expanded bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.toolsExpanded == expanded {
		return
	}
	v.toolsExpanded = expanded
	_ = v.paintLocked()
}

func (v *ChatWindow) ToggleToolsExpanded() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.toolsExpanded = !v.toolsExpanded
	_ = v.paintLocked()
	return v.toolsExpanded
}

// RefreshToolCards repaints elapsed times while a tool is still running.
func (v *ChatWindow) RefreshToolCards() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, card := range v.toolCards {
		if !card.Done {
			_ = v.paintLocked()
			return
		}
	}
}

func (v *ChatWindow) SetLive(rows []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.offset > 0 {
		// While the user is looking at history, keep the same document rows
		// visible as the transient streamed reply grows or shrinks.
		v.offset = max(0, v.offset+len(rows)-len(v.live))
	}
	v.live = append([]string(nil), rows...)
	_ = v.paintLocked()
}

// ScrolledTop returns the document row at the top, including the live reply.
// A negative result means the user is following the latest output.
func (v *ChatWindow) ScrolledTop() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.offset == 0 {
		return -1
	}
	width, top, bottom := v.region()
	if width < 2 || bottom < top {
		return -1
	}
	return max(0, len(v.documentRowsLocked(width))+len(v.live)-(bottom-top+1)-v.offset)
}

// BrowseStatus is placed in the footer's right-hand status slot while browsing history.
func (v *ChatWindow) BrowseStatus() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.reading || v.offset <= 0 {
		return ""
	}
	if v.StatusText != nil {
		return v.StatusText(v.offset)
	}
	return fmt.Sprintf("Browsing history · %d rows below · PgDn to latest", v.offset)
}

func (v *ChatWindow) Scroll(pages int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.flushQueuedScrollLocked()
	_, top, bottom := v.region()
	if pages == 0 {
		v.offset = 0
	} else {
		v.offset = max(0, v.offset+pages*max(1, bottom-top))
	}
	_ = v.paintLocked()
}

// ScrollLines moves only the transcript, leaving the input cursor untouched.
func (v *ChatWindow) BrowsePosition(width int) (firstRow, totalRows int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, top, bottom := v.region()
	if width < 2 || bottom < top {
		return 0, 0
	}
	height := bottom - top + 1
	totalRows = len(v.documentRowsLocked(width))
	firstRow = max(0, totalRows-height-v.offset)
	return firstRow, totalRows
}

func (v *ChatWindow) Transcript(width int) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return strings.Join(v.documentRowsLocked(width), "\n")
}

func (v *ChatWindow) SetTranscriptTop(row, width int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.flushQueuedScrollLocked()
	_, top, bottom := v.region()
	height := max(1, bottom-top+1)
	total := len(v.documentRowsLocked(width))
	v.offset = max(0, total-height-row)
	v.previous = nil
	if !v.reading {
		_ = v.paintLocked()
	}
}

func (v *ChatWindow) SetReading(reading bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.reading == reading {
		return
	}
	v.flushQueuedScrollLocked()
	v.reading = reading
	if !reading {
		v.previous = nil
		_ = v.paintLocked()
	}
}

func (v *ChatWindow) DocumentRowAtViewportPosition(position int, width int) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if width < 2 {
		return 0
	}
	rows := v.documentRowsLocked(width)
	_, top, bottom := v.region()
	height := max(1, bottom-top+1)
	start := max(0, len(rows)-height-v.offset)
	return min(max(0, start+position), max(0, len(rows)-1))
}

func (v *ChatWindow) documentRowsLocked(width int) []string {
	var rows []string
	if v.Title != nil {
		rows = append(rows, v.Title(width), "")
	}
	for _, entry := range v.entries {
		if entry.tool != nil {
			rows = append(rows, renderToolCard(entry.tool, v.toolsExpanded, width)...)
			continue
		}
		rows = append(rows, strings.Split(ansi.Hardwrap(entry.text, width-1, true), "\n")...)
	}
	if v.partial != "" {
		rows = append(rows, strings.Split(ansi.Hardwrap(v.partial, width-1, true), "\n")...)
	}
	return rows
}

func renderToolCard(card *ToolCard, expanded bool, width int) []string {
	if width < 8 {
		width = 8
	}
	pal := theme.Current()
	style := func(code, text string) string {
		if code == "" {
			return text
		}
		return "\x1b[" + code + "m" + text + "\x1b[0m"
	}
	border := style(pal.Tool, "│")
	wrap := func(prefix string, prefixWidth int, text string) []string {
		if text == "" {
			return nil
		}
		wrapped := strings.Split(ansi.Hardwrap(text, max(1, width-prefixWidth-1), true), "\n")
		for i := range wrapped {
			wrapped[i] = prefix + wrapped[i]
		}
		return wrapped
	}
	rows := wrap(style(pal.Tool, "┌─ "), 3, style(pal.Tool, card.Title))
	if expanded && card.Arguments != "" {
		rows = append(rows, wrap(border+" ", 2, "Arguments:")...)
		for _, line := range strings.Split(strings.TrimSuffix(card.Arguments, "\n"), "\n") {
			rows = append(rows, wrap(border+"   ", 4, line)...)
		}
	}
	outputLines := strings.Split(strings.TrimSuffix(card.Output, "\n"), "\n")
	if card.Output == "" {
		outputLines = nil
	}
	shown := outputLines
	limit := card.PreviewLines
	if !expanded && len(shown) > limit {
		if card.PreviewTail {
			shown = shown[len(shown)-limit:]
		} else {
			shown = shown[:limit]
		}
	}
	for _, line := range shown {
		rows = append(rows, wrap(border+" ", 2, style(pal.Muted, line))...)
	}
	hidden := len(outputLines) - len(shown)
	if hidden > 0 || expanded && (len(outputLines) > limit || card.Arguments != "") {
		hint := fmt.Sprintf("... (%d more lines, Ctrl+O to expand)", hidden)
		if expanded {
			hint = "Ctrl+O to collapse"
		}
		rows = append(rows, wrap(border+" ", 2, style(pal.Muted, hint))...)
	}
	status := "Running"
	if card.Done {
		status = "Took " + formatCardDuration(card.Duration)
		if card.Failed {
			status = style(pal.Error, "Failed · ") + style(pal.Muted, formatCardDuration(card.Duration))
		} else {
			status = style(pal.Muted, status)
		}
	} else {
		status = style(pal.Muted, fmt.Sprintf("Running · %.1fs", time.Since(card.StartedAt).Seconds()))
	}
	rows = append(rows, style(pal.Tool, "└─ ")+status)
	return rows
}

func formatCardDuration(duration time.Duration) string {
	if duration < time.Minute {
		return fmt.Sprintf("%.1fs", duration.Seconds())
	}
	return fmt.Sprintf("%dm %02ds", int(duration/time.Minute), int(duration/time.Second)%60)
}

func (v *ChatWindow) ScrollLines(lines int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.flushQueuedScrollLocked()
	v.offset = max(0, v.offset+lines)
	_ = v.paintLocked()
}

// QueueScrollLines coalesces rapid mouse-wheel packets into short paint bursts,
// leaving the input loop responsive to Esc while the user scrolls quickly.
func (v *ChatWindow) QueueScrollLines(lines int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pendingScrollLines += lines
	if v.pendingScrollTimer != nil {
		return
	}
	epoch := v.pendingScrollEpoch
	v.pendingScrollTimer = time.AfterFunc(35*time.Millisecond, func() {
		v.flushQueuedScroll(epoch)
	})
}

func (v *ChatWindow) flushQueuedScroll(epoch uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if epoch != v.pendingScrollEpoch {
		return
	}
	v.pendingScrollTimer = nil
	v.applyQueuedScrollLocked()
	_ = v.paintLocked()
}

func (v *ChatWindow) applyQueuedScrollLocked() {
	v.offset = max(0, v.offset+v.pendingScrollLines)
	v.pendingScrollLines = 0
}

func (v *ChatWindow) flushQueuedScrollLocked() {
	v.pendingScrollEpoch++
	if v.pendingScrollTimer != nil {
		v.pendingScrollTimer.Stop()
		v.pendingScrollTimer = nil
	}
	v.applyQueuedScrollLocked()
}

// FlushPendingScroll applies buffered wheel movement before a mode transition
// or another scroll command so an old timer cannot overwrite the new position.
func (v *ChatWindow) FlushPendingScroll() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.flushQueuedScrollLocked()
	_ = v.paintLocked()
}

// CancelPendingScroll drops buffered wheel movement after Esc interrupts a
// rapid scroll burst.
func (v *ChatWindow) CancelPendingScroll() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pendingScrollEpoch++
	if v.pendingScrollTimer != nil {
		v.pendingScrollTimer.Stop()
		v.pendingScrollTimer = nil
	}
	v.pendingScrollLines = 0
	_ = v.paintLocked()
}

func (v *ChatWindow) Paint(invalidate bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if invalidate {
		v.previous = nil
	}
	_ = v.paintLocked()
}

// RestoreRegion restores affected rows from the last painted viewport. A whole
// row must be restored because either card edge may have covered half a glyph.
// This does not clear the frame, change its layout or move the viewport.
func (v *ChatWindow) RestoreRegion(top, left, width, height int) {
	if width < 1 || height < 1 || left < 1 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.paintOverlayLocked(top, 1, make([]string, height))
}

// PaintOverlay composes the card and the original row in cell coordinates before
// sending it to the terminal. Clipped wide glyphs become theme-colored spaces;
// neither the card nor its removal can leave a half glyph outside its bounds.
func (v *ChatWindow) PaintOverlay(top, left int, rows []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.paintOverlayLocked(top, left, rows)
}

func (v *ChatWindow) paintOverlayLocked(top, left int, rows []string) {
	width, _, _ := v.region()
	if left < 1 || width < 2 {
		return
	}
	var frame strings.Builder
	frame.WriteString("7")
	for n, overlay := range rows {
		y := top + n
		i := y - v.lastTop
		if i < 0 || i >= len(v.previous) {
			continue
		}
		original := v.previous[i]
		line := screenCellSlice(original, 0, width-1)
		if overlay != "" {
			end := left - 1 + ansi.StringWidth(overlay)
			line = screenCellSlice(original, 0, left-1) + "[0m" + themeBackgroundSeq() + overlay + "[0m" + themeBackgroundSeq() + screenCellSlice(original, end, width-1)
		}
		fmt.Fprintf(&frame, "[%d;1H[0m%s%s", y, themeBackgroundSeq(), line)
	}
	frame.WriteString("[0m8")
	_, _ = io.WriteString(v.out, frame.String())
}

// screenCellSlice preserves cell positions, styles and grapheme boundaries.
// ansi.Cut can include the whole double-width glyph when start points at its
// second cell, making the returned slice one column too wide.
func screenCellSlice(row string, start, end int) string {
	if end <= start {
		return ""
	}
	var out strings.Builder
	column, filled := 0, 0
	for len(row) > 0 {
		seq, width, n, _ := ansi.DecodeSequence(row, 0, nil)
		if n == 0 {
			break
		}
		row = row[n:]
		if width == 0 {
			out.WriteString(seq)
			continue
		}
		lo, hi := max(start, column), min(end, column+width)
		if hi > lo {
			if lo == column && hi == column+width {
				out.WriteString(seq)
			} else {
				out.WriteString(strings.Repeat(" ", hi-lo))
			}
			filled += hi - lo
		}
		column += width
	}
	out.WriteString("[0m" + themeBackgroundSeq())
	out.WriteString(strings.Repeat(" ", end-start-filled))
	return out.String()
}

func (v *ChatWindow) Reset() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pendingScrollEpoch++
	if v.pendingScrollTimer != nil {
		v.pendingScrollTimer.Stop()
		v.pendingScrollTimer = nil
	}
	v.pendingScrollLines = 0
	v.entries = nil
	v.toolCards = nil
	v.toolsExpanded = false
	v.partial = ""
	v.pending = ""
	v.live = nil
	v.offset = 0
	v.previous = nil
	_ = v.paintLocked()
}

func (v *ChatWindow) paintLocked() error {
	if v.reading {
		return nil
	}
	width, top, bottom := v.region()
	if width < 2 || top < 1 || bottom < top {
		return nil
	}
	height := bottom - top + 1
	document := v.documentRowsLocked(width)
	document = append(document, v.live...)
	v.offset = min(v.offset, max(0, len(document)-height))
	end := len(document) - v.offset
	start := max(0, end-height)
	rows := make([]string, height)
	copy(rows, document[start:end])
	if v.selecting {
		copy(rows, v.selectionViewport)
		for i := range rows {
			rows[i] = highlightSelection(rows[i], i, v.selectionRow1, v.selectionCol1, v.selectionRow2, v.selectionCol2)
		}
	}
	var frame strings.Builder
	frame.WriteString("\x1b7")
	for i, row := range rows {
		if v.lastTop != top || v.lastWidth != width || len(v.previous) != height || v.previous[i] != row {
			fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[0m\x1b[2K%s", top+i, ansi.Truncate(row, width-1, ""))
		}
	}
	frame.WriteString("\x1b[0m\x1b8")
	_, err := io.WriteString(v.out, frame.String())
	v.previous = rows
	v.lastTop = top
	v.lastWidth = width
	return err
}
