package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func TestExportCommandWritesStandaloneHTMLWithoutPrompt(t *testing.T) {
	t.Chdir(t.TempDir())
	var out bytes.Buffer
	h := store.Store{}
	a := app{history: h, session: h.New("A transcript", "test.model"), out: &out, lang: "en", editor: terminal.New(os.Stdin, &out)}
	a.session.Turns = []store.Turn{{User: "<script>alert(1)</script>", Assistant: "**Bold** [unsafe](javascript:alert%281%29)", Model: "test.model", Status: "complete"}}
	for range 2 {
		a.command("/export")
	}
	files, err := filepath.Glob("hoshi-*.html")
	if err != nil || len(files) != 2 {
		t.Fatalf("exports=%v err=%v, output=%q", files, err, out.String())
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		html := string(data)
		for _, want := range []string{
			"A transcript",
			"&lt;script&gt;alert(1)&lt;/script&gt;",
			"<strong>Bold</strong>",
			"id=\"theme\"",
			"id=\"sidebar\"",
			"aria-label=\"Turns\"",
			"class=\"tree-item\"",
			"@media(max-width:760px)",
			"Copy code",
		} {
			if !strings.Contains(html, want) {
				t.Errorf("missing %q", want)
			}
		}
		if strings.Contains(html, "href=\"javascript:") || strings.Contains(html, "<script>alert(1)") {
			t.Fatal("unsafe transcript HTML")
		}
	}
}
