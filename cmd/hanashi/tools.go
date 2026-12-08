package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
)

const (
	readFileMaxBytes = 1 << 20
	readFileMaxLines = 500
	readFileMaxChars = 8 << 10
	toolSchemaBudget = 96
	toolInputReserve = 7000
)

var readFileTool = chat.ToolDefinition{
	Name:        "read_file",
	Description: "Read a UTF-8 text file from the current workspace. Paths must be workspace-relative. Use offset (1-based line) and limit to read a section of a large file.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":   map[string]any{"type": "string", "description": "Workspace-relative file path"},
			"offset": map[string]any{"type": "integer", "minimum": 1, "description": "1-based first line; defaults to 1"},
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": readFileMaxLines, "description": "Maximum lines to return; defaults to 200"},
		},
		"required":             []string{"path"},
		"additionalProperties": false,
	},
}

type readFileArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func workspaceFileTool(ctx context.Context, call chat.ToolCall) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if call.Name != readFileTool.Name {
		return "", errors.New("unsupported tool")
	}
	var args readFileArgs
	dec := json.NewDecoder(strings.NewReader(call.Arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", errors.New("read_file expects path, offset, and limit arguments")
	}
	if dec.Decode(new(any)) != io.EOF {
		return "", errors.New("read_file accepts one JSON object")
	}
	if args.Path == "" || filepath.IsAbs(args.Path) || args.Offset < 0 || args.Limit < 0 {
		return "", errors.New("path must be workspace-relative and line range values must be positive")
	}
	if args.Offset == 0 {
		args.Offset = 1
	}
	if args.Limit == 0 {
		args.Limit = 200
	}
	if args.Offset < 1 || args.Limit < 1 || args.Limit > readFileMaxLines {
		return "", fmt.Errorf("offset must be positive and limit must be at most %d", readFileMaxLines)
	}
	clean := filepath.Clean(args.Path)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("path must stay inside the workspace")
	}
	for _, segment := range strings.Split(filepath.ToSlash(clean), "/") {
		if deniedWorkspacePath(segment) {
			return "", errors.New("this path is not available to read_file")
		}
	}
	root, err := os.Getwd()
	if err != nil {
		return "", errors.New("cannot determine workspace directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", errors.New("cannot resolve workspace directory")
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, clean))
	if err != nil {
		return "", errors.New("file does not exist or cannot be resolved")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path resolves outside the workspace")
	}
	for _, segment := range strings.Split(filepath.ToSlash(rel), "/") {
		if deniedWorkspacePath(segment) {
			return "", errors.New("this path is not available to read_file")
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("cannot open file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("read_file only reads regular files")
	}
	if info.Size() > readFileMaxBytes {
		return "", fmt.Errorf("file exceeds the %d byte read limit; request a smaller text file", readFileMaxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, readFileMaxBytes+1))
	if err != nil || len(data) > readFileMaxBytes {
		return "", errors.New("cannot read file within the size limit")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("read_file only returns UTF-8 text files")
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if args.Offset > len(lines)+1 {
		return "", fmt.Errorf("offset %d is past the end of the file", args.Offset)
	}
	start := min(args.Offset-1, len(lines))
	end := min(start+args.Limit, len(lines))
	var out strings.Builder
	fmt.Fprintf(&out, "File: %s (lines %d-%d of %d)\n", filepath.ToSlash(rel), start+1, end, len(lines))
	for i := start; i < end; i++ {
		line := fmt.Sprintf("%5d  %s\n", i+1, lines[i])
		if out.Len()+len(line) > readFileMaxChars {
			out.WriteString("[output truncated; request a smaller line range]\n")
			break
		}
		out.WriteString(line)
	}
	if end < len(lines) {
		fmt.Fprintf(&out, "[more lines available from offset %d]\n", end+1)
	}
	return out.String(), nil
}

func requiresReadFile(prompt string) bool {
	lower := strings.ToLower(prompt)
	for _, marker := range []string{"read_file", "readme", ".md", ".go", ".txt", ".toml", ".json", ".yaml", ".yml", "read file", "open file", "inspect file", "读取文件", "阅读文件", "查看文件", "文件内容"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return (strings.Contains(lower, "读取") || strings.Contains(lower, "阅读") || strings.Contains(lower, "查看") || strings.Contains(lower, "打开")) && strings.Contains(lower, "文件")
}

func deniedWorkspacePath(name string) bool {
	lower := strings.ToLower(name)
	if lower == ".git" || lower == ".ssh" || lower == "secrets" || lower == "age.key" || lower == "id_rsa" || lower == "id_ed25519" {
		return true
	}
	if strings.HasPrefix(lower, ".env") && lower != ".env.example" {
		return true
	}
	for _, suffix := range []string{".secret", ".pem", ".key", ".p12", ".pfx"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}
