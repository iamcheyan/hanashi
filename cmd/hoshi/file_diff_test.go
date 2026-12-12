package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
)

func TestFullToolsShowDiffOutsideGit(t *testing.T) {
	dir := t.TempDir() // no .git
	path := filepath.Join(dir, "notes.txt")
	call := func(name string, args any) (chat.ToolOutput, error) {
		raw, _ := json.Marshal(args)
		return fullToolHandler(context.Background(), chat.ToolCall{Name: name, Arguments: string(raw)})
	}
	result, err := call("write", map[string]any{"path": path, "content": "alpha\nbeta\n"})
	if err != nil || result.Text != "Successfully wrote to "+path || len(result.Details) != 0 || !strings.Contains(result.Preview, "(new file)") || !strings.Contains(result.Preview, "+alpha") || !strings.Contains(result.Preview, "+beta") {
		t.Fatalf("new file diff: %+v %v", result, err)
	}
	result, err = call("edit", map[string]any{"path": path, "edits": []map[string]string{{"oldText": "beta", "newText": "gamma"}}})
	var details piEditDiffDetails
	if err != nil || result.Text != "Successfully replaced 1 block(s) in "+path+"." || json.Unmarshal(result.Details, &details) != nil {
		t.Fatalf("edit result: %+v %v", result, err)
	}
	wantPatch := "--- " + path + "\n+++ " + path + "\n@@ -1,2 +1,2 @@\n alpha\n-beta\n+gamma\n"
	if details.Patch != wantPatch || details.Diff != " 1 alpha\n-2 beta\n+2 gamma" || result.Preview != details.Diff || details.FirstChangedLine == nil || *details.FirstChangedLine != 2 {
		t.Fatalf("edit details: %+v", details)
	}
	result, err = call("write", map[string]any{"path": path, "content": "new\n"})
	if err != nil || !strings.Contains(result.Preview, "-alpha") || !strings.Contains(result.Preview, "+new") {
		t.Fatalf("overwrite diff: %+v %v", result, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "new\n" {
		t.Fatalf("saved: %q %v", data, err)
	}
}

func TestStyleFileDiffUsesPiAddedRemovedAndContextColors(t *testing.T) {
	plain := "--- before\n+++ after\n context\n+added\n-removed"
	got := styleFileDiff(plain, true)
	for _, want := range []string{"\x1b[90m--- before\x1b[0m", "\x1b[90m context\x1b[0m", "\x1b[32m+added\x1b[0m", "\x1b[31m-removed\x1b[0m"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if got := styleFileDiff(plain, false); strings.Contains(got, "\x1b[") || !strings.Contains(got, "  +added") || !strings.Contains(got, "  -removed") {
		t.Fatalf("plain diff changed unexpectedly: %q", got)
	}
}

func TestFileDiffFinalNewlineAndUnsafeControl(t *testing.T) {
	got := fileChangeDiff("line\n", "line\x1b[2J", true)
	if !strings.Contains(got, "no final newline") || strings.Contains(got, "\x1b") {
		t.Fatalf("unsafe or missing newline diff: %q", got)
	}
}

func TestFileDiffBounded(t *testing.T) {
	old := strings.Repeat("old\n", 1200)
	newText := strings.Repeat("new\n", 1200)
	if got := fileChangeDiff(old, newText, true); len(got) > 17000 {
		t.Fatalf("diff too long: %d", len(got))
	}
	if got := fileChangeDiff(strings.Repeat("a", 2<<20), "x", true); !strings.Contains(got, "omitted") {
		t.Fatalf("large diff: %q", got)
	}
}

func TestEditDiffKeepsLargeFileLineNumbersAndFinalNewline(t *testing.T) {
	prefix := strings.Repeat("unchanged\n", 1800)
	got := editDiff("notes.txt", prefix+"before", prefix+"after")
	if got.FirstChangedLine == nil || *got.FirstChangedLine != 1801 || !strings.Contains(got.Patch, "@@ -1797,5 +1797,5 @@") || strings.Count(got.Patch, "No newline at end of file") != 2 {
		t.Fatalf("large file diff: %+v", got)
	}
}

func TestEditDiffReturnsSeparatedHunksAndMissingFinalNewline(t *testing.T) {
	before := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\nm"
	after := "a\nB\nc\nd\ne\nf\ng\nh\ni\nj\nK\nl\nm"
	got := editDiff("x.txt", before, after)
	if strings.Count(got.Patch, "@@ ") != 2 || strings.Count(got.Patch, "\\ No newline at end of file") != 1 {
		t.Fatalf("expected two unified hunks and EOF markers: %+v", got)
	}
	if got.FirstChangedLine == nil || *got.FirstChangedLine != 2 || !strings.Contains(got.Diff, "+ 2 B") || !strings.Contains(got.Diff, "+11 K") {
		t.Fatalf("unexpected display diff: %+v", got)
	}
}
