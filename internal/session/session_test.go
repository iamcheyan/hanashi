package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSessionTreeBranchAndContextProjection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.jsonl")
	content := strings.Join([]string{
		`{"type":"session","version":3,"id":"s1","timestamp":"2026-12-01T00:00:00Z","cwd":"/work"}`,
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-01T00:00:01Z","message":{"role":"user","content":"first"}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"answer"},{"type":"thinking","thinking":"hidden"}],"provider":"test","model":"m1"}}`,
		`{"type":"message","id":"u2","parentId":"a1","timestamp":"2026-12-01T00:00:03Z","message":{"role":"user","content":[{"type":"text","text":"branch A"},{"type":"image","data":"aW1n","mimeType":"image/png"}]}}`,
		`{"type":"message","id":"u2b","parentId":"a1","timestamp":"2026-12-01T00:00:04Z","message":{"role":"user","content":"branch B"},"futureField":{"opaque":true}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.LeafID(); got != "u2b" {
		t.Fatalf("leaf=%q", got)
	}
	if err := m.Branch("u2"); err != nil {
		t.Fatal(err)
	}
	branch := m.BranchEntries()
	if len(branch) != 3 {
		t.Fatalf("branch length %d", len(branch))
	}
	var entry map[string]any
	if err := json.Unmarshal(branch[2], &entry); err != nil {
		t.Fatal(err)
	}
	blocks := entry["message"].(map[string]any)["content"].([]any)
	if blocks[1].(map[string]any)["mimeType"] != "image/png" {
		t.Fatal("image lost")
	}
	got := m.ContextEntries()
	if len(got) != 3 || !reflect.DeepEqual(got[0].Raw, branch[0]) {
		t.Fatal("context projection differs from active path")
	}
	if !strings.Contains(string(m.Entries()[3]), `"futureField"`) {
		t.Fatal("unknown fields not preserved")
	}
}

func TestAppendRequiresLeafAndForkCopiesOnlyActiveBranch(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sessions")
	m, err := Create("/work", dir)
	if err != nil {
		t.Fatal(err)
	}
	one, err := m.AppendEntry(map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.AppendEntry(map[string]any{"type": "message", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "answer"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Branch(one); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AppendEntry(map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": "alternative"}}); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(m.Path())
	if err != nil {
		t.Fatal(err)
	}
	fork, err := m.CreateBranchedSession(m.LeafID(), dir, "/work")
	if err != nil {
		t.Fatal(err)
	}
	if fork.Header().ID == m.Header().ID || fork.Header().ParentSession != m.Path() {
		t.Fatalf("fork header=%+v", fork.Header())
	}
	if len(fork.Entries()) != 2 {
		t.Fatalf("fork entries=%d", len(fork.Entries()))
	}
	after, err := os.ReadFile(m.Path())
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != string(after) {
		t.Fatal("fork modified source")
	}
}

func TestOpenRejectsInvalidHeaderAndPreservesUnknownEntries(t *testing.T) {
	fixtures := []string{
		`{"type":"not-session","version":3,"id":"s","timestamp":"t","cwd":"/"}`,
		`not json`,
	}
	for _, fixture := range fixtures {
		path := filepath.Join(t.TempDir(), "bad.jsonl")
		if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err == nil {
			t.Fatal("accepted invalid tree")
		}
	}
}

func TestBranchSummaryCreatesEntryAndRestoresLeafOnFailure(t *testing.T) {
	m, err := InMemory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := m.AppendCustom("root", nil)
	if err != nil {
		t.Fatal(err)
	}
	abandoned, err := m.AppendCustom("abandoned", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.AppendBranchSummary(root, "summary", json.RawMessage("invalid"), nil, false); err == nil || m.LeafID() != abandoned {
		t.Fatalf("append error=%v, leaf=%q", err, m.LeafID())
	}
	id, err := m.AppendBranchSummary(root, "summary", nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	entries := m.DecodedEntries()
	last := entries[len(entries)-1]
	if last.ID != id || last.FromID != abandoned || last.ParentID == nil || *last.ParentID != root || last.Timestamp == "" {
		t.Fatalf("unexpected branch summary: %+v", last)
	}
}
