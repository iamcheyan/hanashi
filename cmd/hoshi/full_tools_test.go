package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
)

func callFullTool(ctx context.Context, name string, args any) (string, error) {
	raw, _ := json.Marshal(args)
	return fullToolHandler(ctx, chat.ToolCall{Name: name, Arguments: string(raw)})
}

func TestFullWriteCreatesParentsOverwritesAndAllowsOutside(t *testing.T) {
	chdirTempWorkspace(t)
	outside := filepath.Join(t.TempDir(), "sub", "file.txt")
	for _, content := range []string{"你好\n", ""} {
		if _, err := callFullTool(context.Background(), "write", map[string]any{"path": outside, "content": content}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(outside)
		if err != nil || string(data) != content {
			t.Fatalf("data=%q err=%v", data, err)
		}
	}
	t.Setenv("HOME", t.TempDir())
	if _, err := callFullTool(context.Background(), "write", map[string]any{"path": "~/nested/test.txt", "content": "home"}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "nested/test.txt")); err != nil || string(data) != "home" {
		t.Fatalf("data=%q err=%v", data, err)
	}
}

func TestFullToolsValidateArgumentsBeforeMutation(t *testing.T) {
	chdirTempWorkspace(t)
	tests := []struct{ name, raw string }{
		{"write", `null`}, {"write", `[]`}, {"write", `{} {}`}, {"write", `{"path":"file"}`},
		{"write", `{"path":"file","content":null}`}, {"write", `{"path":"file","content":1}`},
		{"write", `{"path":" ","content":"x"}`}, {"write", `{"path":"a\u0000b","content":"x"}`},
		{"edit", `{"path":"file","edits":[]}`}, {"edit", `{"path":"file","edits":{}}`},
		{"shell", `{"command":""}`}, {"shell", `{"command":null}`}, {"shell", `{"command":"true","timeout":0}`},
		{"shell", `{"command":"true","timeout":-1}`}, {"shell", `{"command":"true","timeout":null}`},
		{"shell", `{"command":"true","timeout":"1"}`}, {"shell", `{"command":"true","timeout":2147484}`},
	}
	for _, tc := range tests {
		t.Run(tc.name+tc.raw, func(t *testing.T) {
			if _, err := fullToolHandler(context.Background(), chat.ToolCall{Name: tc.name, Arguments: tc.raw}); err == nil {
				t.Fatal("invalid arguments accepted")
			}
		})
	}
	if _, err := os.Stat("file"); !os.IsNotExist(err) {
		t.Fatalf("invalid write created file: %v", err)
	}
}

func TestFullEditOriginalMatchingAndPreservesUntouchedBytes(t *testing.T) {
	chdirTempWorkspace(t)
	original := "\ufeffalpha\r\nbeta\r\ngamma\r\n"
	if err := os.WriteFile("file", []byte(original), 0750); err != nil {
		t.Fatal(err)
	}
	// First edit introduces the second edit's oldText. Both still match the original.
	_, err := callFullTool(context.Background(), "edit", map[string]any{"path": "file", "edits": []map[string]string{
		{"oldText": "gamma", "newText": "done"}, {"oldText": "alpha", "newText": "beta"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile("file")
	if string(data) != "\ufeffbeta\r\nbeta\r\ndone\r\n" {
		t.Fatalf("unexpected content: %q", data)
	}
	st, _ := os.Stat("file")
	if st.Mode().Perm() != 0750 {
		t.Fatalf("mode changed: %v", st.Mode())
	}
}

func TestFullEditValidationLeavesOriginalIntact(t *testing.T) {
	chdirTempWorkspace(t)
	original := "ababa\nunique\nother\n"
	tests := []any{
		[]map[string]any{{"oldText": "aba", "newText": "x"}}, // overlapping occurrences
		[]map[string]any{{"oldText": "unique", "newText": "x"}, {"oldText": "nique", "newText": "y"}},
		[]map[string]any{{"oldText": "unique", "newText": "x"}, {"oldText": "missing", "newText": "y"}},
		[]map[string]any{{"oldText": "unique"}},
		[]map[string]any{{"oldText": "unique", "newText": nil}},
		[]map[string]any{{"oldText": "", "newText": "x"}},
		[]map[string]any{{"oldText": "unique", "newText": "unique"}},
	}
	for _, edits := range tests {
		if err := os.WriteFile("file", []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := callFullTool(context.Background(), "edit", map[string]any{"path": "file", "edits": edits}); err == nil {
			t.Fatalf("accepted edits=%v", edits)
		}
		data, _ := os.ReadFile("file")
		if string(data) != original {
			t.Fatalf("failed edit mutated file: %q", data)
		}
	}
}

func TestFullToolsCanceledBeforeSideEffectsAndReadOnlyDispatch(t *testing.T) {
	chdirTempWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, name := range []string{"write", "edit", "shell"} {
		_, err := callFullTool(ctx, name, map[string]any{"path": "file", "content": "x", "command": "touch file"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: name, Arguments: `{}`}); err == nil {
			t.Fatalf("read-only dispatch accepted %s", name)
		}
	}
	if _, err := os.Stat("file"); !os.IsNotExist(err) {
		t.Fatal("canceled tool created file")
	}
}

func TestFullShellOutputErrorsAndTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell commands")
	}
	chdirTempWorkspace(t)
	text, err := callFullTool(context.Background(), "shell", map[string]any{"command": "printf stdout; printf stderr >&2; pwd"})
	if err != nil || !strings.Contains(text, "stdout") || !strings.Contains(text, "stderr") {
		t.Fatalf("text=%q err=%v", text, err)
	}
	_, err = callFullTool(context.Background(), "shell", map[string]any{"command": "printf failed >&2; exit 7"})
	if err == nil || !strings.Contains(err.Error(), "failed") || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("err=%v", err)
	}
	for _, command := range []string{"printf started; sleep 30", "sleep 30 & wait", "sleep 30 & exit 0"} {
		start := time.Now()
		_, err = callFullTool(context.Background(), "shell", map[string]any{"command": command, "timeout": 0.1})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Fatalf("command=%q elapsed=%v err=%v", command, time.Since(start), err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	_, err = callFullTool(ctx, "shell", map[string]any{"command": "sleep 30 & wait"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

func TestFullShellTruncationPersistsFullOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell commands")
	}
	chdirTempWorkspace(t)
	for _, tc := range []struct {
		command string
		length  int
		suffix  string
	}{
		{"i=0; while [ $i -lt 2100 ]; do printf 'line%04d\\n' $i; i=$((i+1)); done", 2100 * 9, "line2099\n"},
		{"i=0; while [ $i -lt 20000 ]; do printf '你'; i=$((i+1)); done; printf END", 60003, "END"},
	} {
		text, err := callFullTool(context.Background(), "shell", map[string]any{"command": tc.command})
		if err != nil {
			t.Fatal(err)
		}
		body, notice, ok := strings.Cut(text, "\n[output truncated; Full output: ")
		if !ok || !utf8.ValidString(body) || len(body) > shellMaxBytes || strings.Count(strings.TrimSuffix(body, "\n"), "\n") >= shellMaxLines || !strings.HasSuffix(body, tc.suffix) {
			t.Fatalf("invalid truncation: bytes=%d notice=%q", len(body), notice)
		}
		path := strings.TrimSuffix(notice, "]")
		t.Cleanup(func() { os.Remove(path) })
		data, err := os.ReadFile(path)
		if err != nil || len(data) != tc.length {
			t.Fatalf("full output bytes=%d err=%v", len(data), err)
		}
	}
}
