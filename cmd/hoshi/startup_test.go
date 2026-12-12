package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestStartupSessionAndPrint(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	type payload struct {
		Model    string
		Messages []struct{ Role, Content string }
	}
	requests := make(chan payload, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte("{\"data\":[{\"id\":\"fixture.old\"},{\"id\":\"fixture.new\"}]}"))
			return
		}
		var body payload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		requests <- body
		_, _ = w.Write([]byte("{\"choices\":[{\"message\":{\"content\":\"fixture reply\"},\"finish_reason\":\"stop\"}]}"))
	}))
	defer server.Close()
	root := filepath.Join(t.TempDir(), "sessions")
	base := []string{"--session-dir", root, "--provider", "openai", "--endpoint", server.URL + "/v1/chat/completions", "--stream=false", "--no-tools", "--lang", "en"}
	invoke := func(args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		if code := run(append(append([]string{}, base...), args...), nil, &out, &stderr); code != 0 || stderr.Len() > 0 {
			t.Fatalf("run %v returned %d; stdout=%q stderr=%q", args, code, out.String(), stderr.String())
		}
		return out.String()
	}
	request := func() payload {
		t.Helper()
		select {
		case got := <-requests:
			return got
		default:
			t.Fatal("no model request received")
			return payload{}
		}
	}
	id := strings.Repeat("a", 32)
	if got := invoke("--session-id", id, "-n", "First conversation", "--model", "fixture.old", "--print", "initial turn"); got != "✦ fixture reply\n" {
		t.Fatalf("unexpected output: %q", got)
	}
	if req := request(); req.Model != "fixture.old" {
		t.Fatalf("unexpected request: %+v", req)
	}
	attachment, systemExtra := filepath.Join(t.TempDir(), "notes.txt"), filepath.Join(t.TempDir(), "rules.txt")
	for path, content := range map[string]string{attachment: "attachment body", systemExtra: "file rules"} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := invoke("--session", id[:8], "--model", "fixture.new", "@"+attachment, "--print", "--system-prompt", "base rules", "--append-system-prompt", systemExtra, "--append-system-prompt", "extra rules", "follow-up", "--", "-last prompt"); got != "✦ fixture reply\n✦ fixture reply\n" {
		t.Fatalf("unexpected output: %q", got)
	}
	for i, req := range []payload{request(), request()} {
		messages := req.Messages
		if len(messages) != 4+2*i || req.Model != "fixture.new" || messages[0].Role != "system" ||
			!strings.Contains(messages[0].Content, "base rules\n\nfile rules\n\nextra rules") || messages[1].Content != "initial turn" ||
			!strings.Contains(messages[3].Content, "attachment body") || (i == 1 && messages[5].Content != "-last prompt") {
			t.Fatalf("unexpected resumed request %d: %+v", i, req)
		}
	}
	invoke("-c", "-p", "/exit")
	if req := request(); len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != "/exit" {
		t.Fatalf("legacy -p treated prompt as a command: %+v", req)
	}
	invoke("--fork", id, "--name", "Branch", "--print", "forked turn")
	request()
	temporary := filepath.Join(t.TempDir(), "must-not-exist.jsonl")
	invoke("--no-session", "--session", temporary, "--model", "fixture.old", "--print", "in memory")
	if req := request(); len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != "in memory" {
		t.Fatalf("unexpected temporary request: %+v", req)
	}
	if _, err := os.Stat(temporary); !os.IsNotExist(err) {
		t.Fatalf("temporary session touched the named session file: %v", err)
	}
	settings, err := store.Load(store.Options{})
	if err != nil || (store.Store{Root: settings.StateDir, Enabled: true}).LastModel() != "fixture.old" {
		t.Fatalf("temporary session should retain the model preference: settings=%+v err=%v", settings, err)
	}
	h := store.Store{Root: root, PiDir: root, Enabled: true}
	sessions, err := h.ListTranscripts("")
	if err != nil || len(sessions) != 2 || sessions[0].Name != "Branch" || len(sessions[0].Turns) != 5 || len(sessions[1].Turns) != 4 {
		t.Fatalf("fork did not create an independent session: %+v, %v", sessions, err)
	}
	path := filepath.Join(t.TempDir(), "export.html")
	invoke("--export", id, path)
	if data, err := os.ReadFile(path); err != nil || !bytes.Contains(data, []byte("initial turn")) {
		t.Fatalf("export missing original prompt: %v", err)
	}
	if got := invoke("--list-models", "fixture.new"); !strings.Contains(got, "fixture.new") || strings.Contains(got, "fixture.old") {
		t.Fatalf("unexpected filtered models: %q", got)
	}
}
