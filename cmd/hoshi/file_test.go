package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func TestAttachedFileContextErrorPreservesDraft(t *testing.T) {
	var requests int
	var sentText string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		for _, message := range payload.Messages {
			if message.Role == "user" {
				sentText = message.Content
			}
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"code":"context_length_exceeded","message":"private server detail"}}`)
	}))
	defer server.Close()
	var out bytes.Buffer
	history := store.Store{}
	a := app{cfg: store.Settings{Provider: "openai", Thinking: chat.ThinkingAuto}, history: history,
		session: history.New("fixture", "test.model"), backend: chat.NewOpenAI(server.URL+"/v1/chat/completions", true), out: &out, lang: "en"}
	file := &terminal.FilePart{Name: "compare.py", Text: "print('hello')\n"}
	parts := []terminal.Part{{File: file}, {Text: " explain this file"}}
	a.dispatch(parts)
	if requests != 1 || strings.Count(sentText, file.Text) != 1 || !strings.Contains(sentText, file.Name) {
		t.Fatalf("requests=%d sent=%q", requests, sentText)
	}
	if !a.requestFailed || len(a.draft) != 2 || a.draft[0].File != file || a.draft[1].Text != parts[1].Text {
		t.Fatalf("failed attachment request did not retain draft: %+v", a.draft)
	}
	if !strings.Contains(out.String(), "context limit was exceeded") || strings.Contains(out.String(), "private server detail") {
		t.Fatalf("unhelpful or unsafe error: %q", out.String())
	}
}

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
