package terminal

import (
	"io"
	"strings"
)

// BodyBuffer records transcript lines while forwarding them to the screen. The
// full-screen interface reprints these rows after an overlay or a resize, which
// the terminal itself cannot restore.
type BodyBuffer struct {
	w     io.Writer
	rows  []string
	limit int
	part  strings.Builder
}

// NewBodyBuffer keeps at most limit rows of history.
func NewBodyBuffer(w io.Writer, limit int) *BodyBuffer {
	if limit < 1 {
		limit = 1
	}
	return &BodyBuffer{w: w, limit: limit}
}

func (b *BodyBuffer) Write(p []byte) (int, error) {
	if _, err := b.w.Write(p); err != nil {
		return 0, err
	}
	text := string(p)
	for {
		nl := strings.IndexByte(text, '\n')
		if nl < 0 {
			b.part.WriteString(text)
			return len(p), nil
		}
		b.part.WriteString(text[:nl])
		b.appendRow(b.part.String())
		b.part.Reset()
		text = text[nl+1:]
	}
}

func (b *BodyBuffer) appendRow(row string) {
	b.rows = append(b.rows, strings.TrimSuffix(row, "\r"))
	if len(b.rows) > b.limit {
		b.rows = b.rows[len(b.rows)-b.limit:]
	}
}

// Rows returns up to n most recent complete rows.
func (b *BodyBuffer) Rows(n int) []string {
	if n <= 0 || len(b.rows) == 0 {
		return nil
	}
	start := max(0, len(b.rows)-n)
	return b.rows[start:]
}

// Reset drops the recorded history, for example when the session changes.
func (b *BodyBuffer) Reset() {
	b.rows = nil
	b.part.Reset()
}
