package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
)

const (
	shellMaxBytes   = 50 * 1024
	shellMaxLines   = 2000
	shellMaxTimeout = 2147483.647
)

// fullTools are opt-in: callers must only advertise and dispatch these in full mode.
var fullTools = []chat.ToolDefinition{
	{Name: "write", Description: "Create or overwrite a UTF-8 file, creating parent directories. Paths may be relative, absolute, or start with ~/.", Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "required": []string{"path", "content"},
	}},
	{Name: "edit", Description: "Apply exact, unique, non-overlapping replacements against the original UTF-8 file. Batch disjoint edits in one call.", Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "edits": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "properties": map[string]any{"oldText": map[string]any{"type": "string", "minLength": 1}, "newText": map[string]any{"type": "string"}}, "required": []string{"oldText", "newText"}}}}, "required": []string{"path", "edits"},
	}},
	{Name: "shell", Description: "Execute a shell command in the current directory. Returns combined stdout/stderr, limited to the last 2000 lines or 50 KiB. Full truncated output is saved to a temporary file. Optional timeout in seconds; no default timeout.", Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}, "timeout": map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": shellMaxTimeout}}, "required": []string{"command"},
	}},
}

func fullToolHandler(ctx context.Context, call chat.ToolCall) (string, error) {
	return fullToolHandlerWithApproval(ctx, call, nil)
}

func fullToolHandlerWithApproval(ctx context.Context, call chat.ToolCall, approve func(context.Context, chat.ToolCall) error) (string, error) {
	if approve != nil {
		if err := approve(ctx, call); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch call.Name {
	case "write":
		return runWriteTool(ctx, call.Arguments)
	case "edit":
		return runEditTool(ctx, call.Arguments)
	case "shell":
		return runShellTool(ctx, call.Arguments)
	default:
		return "", fmt.Errorf("unsupported full tool: %s", call.Name)
	}
}

// Decode required values explicitly: a missing/null string is different from "".
func fullToolObject(raw string) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := decodeToolArgs(raw, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("tool arguments must be a JSON object")
	}
	return obj, nil
}

func fullToolString(obj map[string]json.RawMessage, key string) (string, error) {
	raw, ok := obj[key]
	var value string
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if !utf8.ValidString(value) {
		return "", fmt.Errorf("%s must be UTF-8", key)
	}
	return value, nil
}

func fullToolPath(obj map[string]json.RawMessage) (string, error) {
	path, err := fullToolString(obj, "path")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return "", errors.New("path must be non-empty and contain no NUL bytes")
	}
	return filepath.Abs(expandPath(path))
}

// Serialize mutations, including calls through different symlink aliases. Keep
// the lock until synchronous filesystem operations have finished after an abort.
var fullMutationMu sync.Mutex

func runWriteTool(ctx context.Context, raw string) (string, error) {
	obj, err := fullToolObject(raw)
	if err != nil {
		return "", err
	}
	path, err := fullToolPath(obj)
	if err != nil {
		return "", err
	}
	content, err := fullToolString(obj, "content")
	if err != nil {
		return "", err
	}
	fullMutationMu.Lock()
	defer fullMutationMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var before []byte
	existed, oversized := false, false
	if st, err := os.Stat(path); err == nil {
		if !st.Mode().IsRegular() {
			return "", errors.New("write requires a regular file")
		}
		existed = true
		oversized = st.Size() > 2<<20
		if !oversized {
			before, err = os.ReadFile(path)
			if err != nil {
				return "", err
			}
			oversized = len(before) > 2<<20
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if oversized {
		return "Successfully wrote file.\n(diff omitted: previous file exceeds 2 MiB)", nil
	}
	return "Successfully wrote file.\n" + fileChangeDiff(string(before), content, existed), nil
}

func runEditTool(ctx context.Context, raw string) (string, error) {
	obj, err := fullToolObject(raw)
	if err != nil {
		return "", err
	}
	path, err := fullToolPath(obj)
	if err != nil {
		return "", err
	}
	var edits []map[string]json.RawMessage
	if json.Unmarshal(obj["edits"], &edits) != nil || len(edits) == 0 {
		return "", errors.New("edits must contain at least one replacement")
	}
	type replacement struct {
		start, end int
		text       string
	}
	replacements := make([]replacement, 0, len(edits))
	fullMutationMu.Lock()
	defer fullMutationMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("edit requires a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("edit requires a UTF-8 text file")
	}
	original := string(data)
	for i, edit := range edits {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		old, err := fullToolString(edit, "oldText")
		if err != nil {
			return "", err
		}
		text, err := fullToolString(edit, "newText")
		if err != nil {
			return "", err
		}
		if old == "" {
			return "", fmt.Errorf("edits[%d].oldText must not be empty", i)
		}
		start := strings.Index(original, old)
		if start < 0 {
			return "", fmt.Errorf("edits[%d].oldText was not found", i)
		}
		// Advance one byte, not len(old), to detect overlapping duplicate matches.
		if strings.Contains(original[start+1:], old) {
			return "", fmt.Errorf("edits[%d].oldText must be unique", i)
		}
		replacements = append(replacements, replacement{start, start + len(old), text})
	}
	sort.Slice(replacements, func(i, j int) bool { return replacements[i].start < replacements[j].start })
	var out strings.Builder
	pos := 0
	for _, r := range replacements {
		if r.start < pos {
			return "", errors.New("edits overlap; merge them into one replacement")
		}
		out.WriteString(original[pos:r.start])
		out.WriteString(r.text)
		pos = r.end
	}
	out.WriteString(original[pos:])
	if out.String() == original {
		return "", errors.New("edit made no changes")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(out.String()), st.Mode().Perm()); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("Successfully replaced %d block(s).\n%s", len(replacements), fileChangeDiff(original, out.String(), true)), nil
}

// shellCapture retains bounded memory while spooling complete output to disk.
// exec serializes writes because stdout and stderr share this writer.
type shellCapture struct {
	file      *os.File
	tail      []byte
	truncated bool
}

func (c *shellCapture) Write(p []byte) (int, error) {
	if _, err := c.file.Write(p); err != nil {
		return 0, err
	}
	c.tail = append(c.tail, p...)
	if len(c.tail) > shellMaxBytes {
		c.tail = append([]byte(nil), c.tail[len(c.tail)-shellMaxBytes:]...)
		for len(c.tail) > 0 && !utf8.RuneStart(c.tail[0]) {
			c.tail = c.tail[1:]
		}
		c.truncated = true
	}
	// A final newline terminates a line, it does not create another output line.
	end := len(c.tail)
	if end > 0 && c.tail[end-1] == '\n' {
		end--
	}
	lines := 1
	for i := end - 1; i >= 0; i-- {
		if c.tail[i] == '\n' {
			lines++
			if lines > shellMaxLines {
				c.tail = c.tail[i+1:]
				c.truncated = true
				break
			}
		}
	}
	return len(p), nil
}

func runShellTool(ctx context.Context, raw string) (string, error) {
	obj, err := fullToolObject(raw)
	if err != nil {
		return "", err
	}
	command, err := fullToolString(obj, "command")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
		return "", errors.New("command must be non-empty and contain no NUL bytes")
	}
	if rawTimeout, ok := obj["timeout"]; ok {
		var seconds float64
		if bytes.Equal(bytes.TrimSpace(rawTimeout), []byte("null")) || json.Unmarshal(rawTimeout, &seconds) != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 || seconds > shellMaxTimeout {
			return "", errors.New("timeout must be a positive number of seconds, at most 2147483.647")
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, max(time.Nanosecond, time.Duration(seconds*float64(time.Second))))
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	shell, argv := "bash", []string{"-c", command}
	if runtime.GOOS == "windows" {
		shell, argv = "cmd", []string{"/C", command}
	}
	cmd := exec.CommandContext(ctx, shell, argv...)
	// Setpgid is Unix-only. Reflection keeps this file buildable on Windows.
	if runtime.GOOS != "windows" {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
		if field := reflect.ValueOf(cmd.SysProcAttr).Elem().FieldByName("Setpgid"); field.IsValid() {
			field.SetBool(true)
		}
		cmd.Cancel = func() error {
			group, err := os.FindProcess(-cmd.Process.Pid)
			if err != nil {
				return err
			}
			return group.Kill()
		}
	}
	cmd.WaitDelay = time.Second
	file, err := os.CreateTemp("", "hoshi-shell-*.log")
	if err != nil {
		return "", err
	}
	capture := &shellCapture{file: file}
	defer func() {
		file.Close()
		if !capture.truncated {
			os.Remove(file.Name())
		}
	}()
	cmd.Stdout, cmd.Stderr = capture, capture
	runErr := cmd.Run()
	closeErr := file.Close()
	text := strings.ToValidUTF8(string(capture.tail), "�")
	if text == "" {
		text = "(no output)"
	}
	if capture.truncated {
		text += "\n[output truncated; Full output: " + file.Name() + "]"
	}
	if closeErr != nil {
		return "", fmt.Errorf("saving shell output: %w", closeErr)
	}
	if err := ctx.Err(); err != nil {
		return text, fmt.Errorf("command canceled or timed out: %w", err)
	}
	if runErr != nil {
		return text, fmt.Errorf("command failed: %w", runErr)
	}
	return text, nil
}

// Keep the writer contract explicit for exec's shared stdout/stderr copy loop.
var _ io.Writer = (*shellCapture)(nil)
