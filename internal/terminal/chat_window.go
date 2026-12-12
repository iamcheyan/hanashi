package terminal

import (
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
)

// ChatWindow owns the document, live reply and viewport independently of the
// terminal cursor. Only Paint writes terminal controls; document writes never do.
type ChatWindow struct {
	Title                                                      func(int) string
	StatusText                                                 func(remainingRows int) string
	mu                                                         sync.Mutex
	out                                                        io.Writer
	region                                                     func() (int, int, int)
	lines                                                      []string
	partial                                                    string
	pending                                                    string
	live                                                       []string
	offset                                                     int
	reading                                                    bool
	previous                                                   []string
	lastTop, lastWidth                                         int
	selecting                                                  bool
	selectionRow1, selectionCol1, selectionRow2, selectionCol2 int
}

func (v *ChatWindow) SelectScreenRange(active bool, row1, col1, row2, col2 int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	width, top, bottom := v.region()
	if width < 2 || bottom < top {
		return
	}
	doc := append(v.documentRowsLocked(width), v.live...)
	first := max(0, len(doc)-(bottom-top+1)-v.offset)
	v.selecting = active
	v.selectionRow1, v.selectionCol1 = first+row1-(top-1), col1
	v.selectionRow2, v.selectionCol2 = first+row2-(top-1), col2
	_ = v.paintLocked()
}

func NewChatWindow(out io.Writer, region func() (int, int, int)) *ChatWindow {
	return &ChatWindow{out: out, region: region}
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
			v.lines = append(v.lines, v.partial)
			v.partial = ""
			s = s[1:]
			if v.offset > 0 {
				width, _, _ := v.region()
				v.offset += len(strings.Split(ansi.Hardwrap(v.lines[len(v.lines)-1], max(1, width-1), true), "\n"))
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
	for _, line := range v.lines {
		rows = append(rows, strings.Split(ansi.Hardwrap(line, width-1, true), "\n")...)
	}
	if v.partial != "" {
		rows = append(rows, strings.Split(ansi.Hardwrap(v.partial, width-1, true), "\n")...)
	}
	return rows
}

func (v *ChatWindow) ScrollLines(lines int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.offset = max(0, v.offset+lines)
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

func (v *ChatWindow) Reset() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.lines = nil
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
		for i := range rows {
			rows[i] = highlightSelection(rows[i], start+i, v.selectionRow1, v.selectionCol1, v.selectionRow2, v.selectionCol2)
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
