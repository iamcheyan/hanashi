package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFullToolsShowDiffOutsideGit(t *testing.T) {
	dir := t.TempDir() // no .git
	path := filepath.Join(dir, "notes.txt")
	result, err := callFullTool(context.Background(), "write", map[string]any{"path": path, "content": "alpha\nbeta\n"})
	if err != nil || !strings.Contains(result, "(new file)") || !strings.Contains(result, "+alpha") || !strings.Contains(result, "+beta") {
		t.Fatalf("new file diff: %q %v", result, err)
	}
	result, err = callFullTool(context.Background(), "edit", map[string]any{"path": path, "edits": []map[string]string{{"oldText": "beta", "newText": "gamma"}}})
	if err != nil || !strings.Contains(result, "-beta") || !strings.Contains(result, "+gamma") {
		t.Fatalf("edit diff: %q %v", result, err)
	}
	result, err = callFullTool(context.Background(), "write", map[string]any{"path": path, "content": "new\n"})
	if err != nil || !strings.Contains(result, "-alpha") || !strings.Contains(result, "+new") {
		t.Fatalf("overwrite diff: %q %v", result, err)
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
