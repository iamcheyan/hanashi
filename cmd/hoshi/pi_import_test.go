package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestPiProjectRootAndSearch(t *testing.T) {
	home := t.TempDir()
	cwd := "/home/test/project"
	root := piProjectRoot(home, cwd)
	if root != filepath.Join(home, ".pi", "agent", "sessions", "--home-test-project--") {
		t.Fatalf("wrong Pi project directory: %s", root)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	data := "{\"type\":\"session\",\"version\":3}\n" +
		"{\"type\":\"message\",\"id\":\"u\",\"message\":{\"role\":\"user\",\"content\":\"needle\"}}\n" +
		"{\"type\":\"message\",\"id\":\"a\",\"parentId\":\"u\",\"message\":{\"role\":\"assistant\",\"content\":\"reply\"}}\n"
	if err := os.WriteFile(filepath.Join(root, "one.jsonl"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	sessions := listPiSessions(root)
	if len(sessions) != 1 || !piSessionMatches(sessions[0], "NEEDLE") || piSessionMatches(sessions[0], "absent") {
		t.Fatalf("wrong current-project Pi sessions: %+v", sessions)
	}
}

func TestNestedPiSessionDiscoveryAndBoundary(t *testing.T) {
	root := t.TempDir()
	data := []byte("{\"type\":\"session\",\"version\":3}\n{\"type\":\"message\",\"id\":\"u\",\"message\":{\"role\":\"user\",\"content\":\"Nested\"}}\n{\"type\":\"message\",\"id\":\"a\",\"parentId\":\"u\",\"message\":{\"role\":\"assistant\",\"content\":\"Reply\"}}\n")
	if err := os.MkdirAll(filepath.Join(root, "2026", "12"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "2026", "12", "one.jsonl"), data, 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outside, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.jsonl")); err != nil {
		t.Fatal(err)
	}
	sessions := listPiSessions(root)
	if len(sessions) != 1 || !strings.HasPrefix(sessions[0].ID, "pi-nested-") {
		t.Fatalf("sessions=%+v", sessions)
	}
	if _, err := loadPiSession(root, strings.TrimPrefix(sessions[0].ID, "pi-")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../outside.jsonl", "nested-Li4vb3V0c2lkZS5qc29ubA", "escape.jsonl"} {
		if _, err := loadPiSession(root, id); err == nil {
			t.Fatalf("accepted unsafe session %q", id)
		}
	}
}

func TestReadPiSessionFollowsCurrentBranchAndIgnoresToolPayloads(t *testing.T) {
	input := strings.Join([]string{
		`{"type":"session","version":3,"id":"session"}`,
		`{"type":"message","id":"u1","message":{"role":"user","content":[{"type":"text","text":"What is this?"}]}}`,
		`{"type":"message","id":"a1","parentId":"u1","message":{"role":"assistant","model":"qwen4","content":[{"type":"text","text":"First part."}]}}`,
		`{"type":"message","id":"tool","parentId":"a1","message":{"role":"toolResult","content":[{"type":"text","text":"tool output"}]}}`,
		`{"type":"message","id":"a2","parentId":"tool","message":{"role":"assistant","content":[{"type":"text","text":"Second part."}]}}`,
		`{"type":"message","id":"u2","parentId":"a2","message":{"role":"user","content":"Next question"}}`,
		`{"type":"message","id":"a3","parentId":"u2","message":{"role":"assistant","content":[{"type":"text","text":"Next answer"}]}}`,
	}, "\n")
	name, turns, err := readPiSession(strings.NewReader(input), "fallback")
	if err != nil {
		t.Fatal(err)
	}
	if name != "" || len(turns) != 2 || turns[0].Assistant != "First part.\nSecond part." || turns[0].Model != "qwen4" || turns[1].Model != "fallback" {
		t.Fatalf("unexpected imported transcript: name=%q turns=%+v", name, turns)
	}
}

func TestReadPiSessionDoesNotPersistAndProvidesStableReadOnlyIdentifier(t *testing.T) {
	path := filepath.Join(t.TempDir(), "topic.jsonl")
	data := strings.Join([]string{`{"type":"session","version":3,"id":"session"}`, `{"type":"message","id":"u","message":{"role":"user","content":"Read only"}}`, `{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","content":"Pi reply"}}`}, "\n")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	session, err := ReadPiSession(path)
	if err != nil || session.ID != "pi-topic.jsonl" || len(session.Turns) != 1 || session.Turns[0].Assistant != "Pi reply" {
		t.Fatalf("Pi read: %+v %v", session, err)
	}
}

func TestImportPiFilePersistsSessionAndRejectsMalformedInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	valid := strings.Join([]string{
		`{"type":"session","version":3,"id":"session"}`,
		`{"type":"message","id":"u","message":{"role":"user","content":"Imported topic"}}`,
		`{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","content":"Imported reply"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	history := store.Store{Root: filepath.Join(dir, "history"), Enabled: true}
	session, err := importPiFile(path, history, "test.model")
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := history.Load(session.ID)
	if err != nil || loaded.Name != "Imported topic" || len(loaded.Turns) != 1 || loaded.Turns[0].Assistant != "Imported reply" {
		t.Fatalf("import was not persisted: session=%+v err=%v", loaded, err)
	}
	badPath := filepath.Join(dir, "broken.jsonl")
	if err := os.WriteFile(badPath, []byte("not-json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := importPiFile(badPath, history, "test.model"); err == nil {
		t.Fatal("malformed Pi JSONL was accepted")
	}
	sessions, err := history.List("")
	if err != nil || len(sessions) != 1 {
		t.Fatalf("invalid import created a session: %d, %v", len(sessions), err)
	}
}
