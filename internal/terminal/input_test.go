package terminal

import (
	"bufio"
	"strings"
	"testing"
)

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
