package terminal

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
)

type key int

const (
	keyText key = iota + 256
	keyLeft
	keyRight
	keyUp
	keyDown
	keyHome
	keyEnd
	keyDelete
	keyPageUp
	keyPageDown
	keyNewline
	keyWordLeft
	keyWordRight
	keyDeleteWordRight
	keyPasteTooLarge
	keyPaste
	keyIgnore
)

type inputEvent struct {
	key  key
	text string
}

type input struct {
	r       *bufio.Reader
	fd      int
	alt     bool
	mu      sync.Mutex
	pending []inputEvent
}

func (in *input) enqueue(k key, text string) {
	in.mu.Lock()
	in.pending = append(in.pending, inputEvent{key: k, text: text})
	in.mu.Unlock()
}

func (in *input) discardPending() {
	in.mu.Lock()
	in.pending = nil
	in.mu.Unlock()
}

func (in *input) next() (key, string, error) {
	in.mu.Lock()
	if len(in.pending) > 0 {
		event := in.pending[0]
		in.pending = in.pending[1:]
		in.mu.Unlock()
		return event.key, event.text, nil
	}
	in.mu.Unlock()
	return in.nextRaw()
}

func (in *input) nextRaw() (key, string, error) {
	r, _, err := in.r.ReadRune()
	if err != nil {
		return 0, "", err
	}
	alt := in.alt
	in.alt = false
	if r == '\x1b' {
		return in.escape()
	}
	if alt && (r == '\r' || r == '\n') {
		return keyNewline, "", nil
	}
	if r < 0x20 || r == 0x7f {
		return key(r), "", nil
	}
	return keyText, cleanText(string(r)), nil
}

func (in *input) escape() (key, string, error) {
	if !in.ready(60) {
		// Remember a standalone Esc so a later Enter also inserts a newline.
		in.alt = true
		return 0x1b, "", nil
	}
	c, err := in.r.ReadByte()
	if errors.Is(err, io.EOF) {
		return 0x1b, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	switch c {
	case '\r', '\n':
		return keyNewline, "", nil
	case 'b':
		return keyWordLeft, "", nil
	case 'f':
		return keyWordRight, "", nil
	case 'd':
		return keyDeleteWordRight, "", nil
	case '[', 'O':
	default:
		_ = in.r.UnreadByte()
		return 0x1b, "", nil
	}
	var params strings.Builder
	for params.Len() < 32 && in.ready(150) {
		b, err := in.r.ReadByte()
		if err != nil {
			return 0, "", err
		}
		if b < 0x20 || b > 0x7e {
			_ = in.r.UnreadByte()
			break
		}
		if b < 0x40 {
			params.WriteByte(b)
			continue
		}
		var k key
		switch b {
		case 'A':
			k = keyUp
		case 'B':
			k = keyDown
		case 'C':
			k = keyRight
			if params.String() == "1;3" || params.String() == "1;5" {
				k = keyWordRight
			}
		case 'D':
			k = keyLeft
			if params.String() == "1;3" || params.String() == "1;5" {
				k = keyWordLeft
			}
		case 'H':
			k = keyHome
		case 'F':
			k = keyEnd
		case 'u':
			if params.String() == "13;2" || params.String() == "13;3" { // CSI-u Shift/Alt+Enter
				k = keyNewline
			}
		case '~':
			switch params.String() {
			case "1", "7":
				k = keyHome
			case "4", "8":
				k = keyEnd
			case "3":
				k = keyDelete
			case "5":
				k = keyPageUp
			case "6":
				k = keyPageDown
			case "27;2;13": // xterm modifyOtherKeys Shift+Enter
				k = keyNewline
			case "200":
				return in.bracketedPaste()
			}
		}
		if k != 0 {
			return k, "", nil
		}
		break
	}
	return keyIgnore, "", nil
}

func (in *input) ready(ms int) bool {
	if in.r.Buffered() != 0 {
		return true
	}
	return readyFD(in.fd, ms)
}

func (in *input) bracketedPaste() (key, string, error) {
	const end = "\x1b[201~"
	const limit = 16 * 1024 * 1024
	var text strings.Builder
	matched := 0
	tooLarge := false
	for {
		b, err := in.r.ReadByte()
		if err != nil {
			return 0, "", err
		}
		if b == end[matched] {
			matched++
			if matched == len(end) {
				if tooLarge {
					return keyPasteTooLarge, "", nil
				}
				return keyPaste, cleanText(ansi.Strip(text.String())), nil
			}
			continue
		}
		if !tooLarge {
			if text.Len()+matched+1 > limit {
				tooLarge = true
			} else {
				text.WriteString(end[:matched])
				if b != end[0] {
					text.WriteByte(b)
				}
			}
		}
		matched = 0
		if b == end[0] {
			matched = 1
		}
	}
}
