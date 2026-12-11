package plugins

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type progressTransport func(*http.Request) (*http.Response, error)

func (f progressTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestFetchReportsActualByteProgress(t *testing.T) {
	m := NewManager(t.TempDir())
	var done, total int64
	m.Client = &http.Client{Transport: progressTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, ContentLength: 12, Body: io.NopCloser(strings.NewReader("hello world!")), Header: make(http.Header)}, nil
	})}
	m.Progress = func(_ string, d, n int64) { done = d; total = n }
	data, err := m.fetch(context.Background(), "https://github.com/iamcheyan/hoshi/releases/download/v1/file.zip", 100)
	if err != nil || string(data) != "hello world!" || done != 12 || total != 12 {
		t.Fatalf("data=%q done=%d total=%d err=%v", data, done, total, err)
	}
}
