package plugins

import "io"

type progressReader struct {
	io.Reader
	report      func(string, int64, int64)
	label       string
	total, done int64
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.done += int64(n)
	r.report(r.label, r.done, r.total)
	return n, err
}
