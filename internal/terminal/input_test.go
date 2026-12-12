package terminal

import (
	"bufio"
	"io"
	"strings"
	"syscall"
	"testing"
)

type interruptedReader struct {
	interrupted bool
	reader      io.Reader
}

func (r *interruptedReader) Read(p []byte) (int, error) {
	if !r.interrupted {
		r.interrupted = true
		return 0, syscall.EINTR
	}
	return r.reader.Read(p)
}

func TestBusyInputEventsAreQueuedAheadOfReader(t *testing.T) {
	in := &input{r: bufio.NewReader(strings.NewReader("z"))}
	in.enqueue(keyText, "a")
	if key, text, err := in.next(); err != nil || key != keyText || text != "a" {
		t.Fatalf("queued event: %v %q %v", key, text, err)
	}
	if key, text, err := in.next(); err != nil || key != keyText || text != "z" {
		t.Fatalf("underlying event: %v %q %v", key, text, err)
	}
}

func TestInputParsesSGRMouseWheel(t *testing.T) {
	for _, tc := range []struct {
		sequence string
		want     key
	}{{"\x1b[<64;12;8M", keyWheelUp}, {"\x1b[<65;12;8M", keyWheelDown}} {
		in := &input{r: bufio.NewReader(strings.NewReader(tc.sequence))}
		got, _, err := in.nextRaw()
		if err != nil || got != tc.want {
			t.Fatalf("sequence %q parsed as %v, %v; want %v", tc.sequence, got, err, tc.want)
		}
	}
}

func TestInputParsesSGRMouseDrag(t *testing.T) {
	for _, tc := range []struct {
		sequence string
		want     key
		text     string
	}{
		{"\x1b[<0;12;8M", keyMousePress, "12;8"},
		{"\x1b[<32;20;9M", keyMouseDrag, "20;9"},
		{"\x1b[<0;20;9m", keyMouseRelease, "20;9"},
	} {
		in := &input{r: bufio.NewReader(strings.NewReader(tc.sequence))}
		got, text, err := in.nextRaw()
		if err != nil || got != tc.want || text != tc.text {
			t.Fatalf("%q: %v %q %v", tc.sequence, got, text, err)
		}
	}
}

func TestSelectedTextUsesScreenColumns(t *testing.T) {
	rows := []string{"a中文b", "second"}
	if got := selectedText(rows, 0, 1, 1, 2); got != "中文b\nsec" {
		t.Fatalf("selection=%q", got)
	}
	if got := selectedText(rows, 1, 2, 0, 1); got != "中文b\nsec" {
		t.Fatalf("reverse selection=%q", got)
	}
}

func TestInputRetriesInterruptedTerminalRead(t *testing.T) {
	in := &input{r: bufio.NewReader(&interruptedReader{reader: strings.NewReader("x")})}
	got, text, err := in.nextRaw()
	if err != nil || got != keyText || text != "x" {
		t.Fatalf("interrupted input read returned %v %q %v", got, text, err)
	}
}

func TestBracketedPasteLimit(t *testing.T) {
	const limit = 16 * 1024 * 1024
	for _, tc := range []struct {
		name string
		size int
		want key
	}{
		{name: "at limit", size: limit, want: keyPaste},
		{name: "over limit", size: limit + 1, want: keyPasteTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := &input{r: bufio.NewReader(strings.NewReader(strings.Repeat("x", tc.size) + "\x1b[201~"))}
			got, _, err := input.bracketedPaste()
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
