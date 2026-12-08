package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
)

func TestWorkspaceFileToolReadsTextAndRejectsOutsidePaths(t *testing.T) {
	root := t.TempDir()
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	if err := os.WriteFile("README.md", []byte("# Hoshi\nsecond line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := workspaceFileTool(context.Background(), chat.ToolCall{Name: "read_file", Arguments: `{"path":"README.md","offset":1,"limit":1}`})
	if err != nil || !strings.Contains(result, "# Hoshi") || strings.Contains(result, "second line") {
		t.Fatalf("result=%q error=%v", result, err)
	}
	if _, err := workspaceFileTool(context.Background(), chat.ToolCall{Name: "read_file", Arguments: `{"path":"../outside.txt"}`}); err == nil {
		t.Fatal("accepted a path outside the workspace")
	}
	if err := os.WriteFile(".env", []byte("SECRET=value"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaceFileTool(context.Background(), chat.ToolCall{Name: "read_file", Arguments: `{"path":".env"}`}); err == nil {
		t.Fatal("accepted a credential file")
	}
}

func TestWorkspaceFileToolRejectsSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), "link.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaceFileTool(context.Background(), chat.ToolCall{Name: "read_file", Arguments: `{"path":"link.txt"}`}); err == nil {
		t.Fatal("read through a symlink outside the workspace")
	}
}

func TestRequiresReadFileForExplicitFileRequests(t *testing.T) {
	for _, prompt := range []string{"Read README.md", "Please use read_file", "请读取配置文件"} {
		if !requiresReadFile(prompt) {
			t.Errorf("requiresReadFile(%q) = false", prompt)
		}
	}
	for _, prompt := range []string{"What is a goroutine?", "Explain this concept"} {
		if requiresReadFile(prompt) {
			t.Errorf("requiresReadFile(%q) = true", prompt)
		}
	}
}
