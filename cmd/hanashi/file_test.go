package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hanashi/internal/store"
	"github.com/iamcheyan/hanashi/internal/terminal"
)

func TestFileSnapshotAndDispatch(t *testing.T) {
	name := filepath.Join(t.TempDir(), "code.go")
	body := "/new\n\t日本語\r\n"
	if err := os.WriteFile(name, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	backend := &testBackend{}
	h := store.Store{}
	a := app{cfg: store.Settings{MaxInput: 4096, MaxOutput: 64}, history: h, session: h.New("fixture", "test.model"), backend: backend, out: &out, lang: "en"}
	p, err := a.readFile(name)
	if err != nil || p.File == nil || p.File.Text != body {
		t.Fatalf("part=%+v err=%v", p, err)
	}
	if err := os.WriteFile(name, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	a.dispatch([]terminal.Part{{Text: "review"}, p, p})
	if len(backend.requests) != 1 {
		t.Fatalf("requests=%d output=%s", len(backend.requests), out.String())
	}
	got := backend.requests[0].Text
	if strings.Count(got, body) != 2 || strings.Count(got, name) != 2 || strings.Contains(got, "changed") {
		t.Fatalf("payload=%q", got)
	}
	for _, data := range [][]byte{{0, 1}, {0xff}} {
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.readFile(name); err == nil {
			t.Fatal("binary accepted")
		}
	}
	if _, err := a.readFile(filepath.Dir(name)); err == nil {
		t.Fatal("directory accepted")
	}
}
