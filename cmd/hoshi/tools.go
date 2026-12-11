package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/images"
	"github.com/iamcheyan/hoshi/internal/store"
)

const (
	readMaxScanBytes = 64 << 20
	readCountMaxSize = 2 << 20
	readDefaultLimit = 200
	readMaxLines     = 500
	readMaxChars     = 12 << 10

	lsDefaultLimit = 150
	lsMaxLimit     = 500
	lsMaxChars     = 8 << 10

	findDefaultLimit = 100
	findMaxLimit     = 300
	findMaxChars     = 8 << 10

	grepDefaultLimit = 50
	grepMaxLimit     = 200
	grepMaxFileBytes = 2 << 20
	grepMaxLineChars = 240
	grepMaxChars     = 10 << 10

	projectContextMaxBytes = 6 << 10
)

type toolLimits struct {
	readDefault, readMax, readChars int
	lsDefault, lsMax, lsChars       int
	findDefault, findMax, findChars int
	grepDefault, grepMax, grepChars int
	grepLineChars                   int
	allowOutside                    bool
}

var normalToolLimits = toolLimits{
	readDefault: readDefaultLimit, readMax: readMaxLines, readChars: readMaxChars,
	lsDefault: lsDefaultLimit, lsMax: lsMaxLimit, lsChars: lsMaxChars,
	findDefault: findDefaultLimit, findMax: findMaxLimit, findChars: findMaxChars,
	grepDefault: grepDefaultLimit, grepMax: grepMaxLimit, grepChars: grepMaxChars,
	grepLineChars: grepMaxLineChars,
}

func styleInstruction(style string) string {
	switch style {
	case store.StyleChatOnly:
		return "Answer the user's questions directly from the conversation and your knowledge. Do not attempt to call tools or output tool-call syntax. If the conversation lacks necessary information, ask the user for it."
	case "brief":
		return "Conserve tokens. Reply concisely in the user's language. Lead with the direct answer, include only essential details, and stop when the question is answered. No greetings, filler, repetition, or closing remarks."
	case "detailed":
		return "Reply thoroughly in the user's language. Explain the reasoning, key details, edge cases, and concrete examples or exact file and line references when relevant. Use clear structure."
	default:
		return ""
	}
}

func appendSystemInstruction(base, extra string) string {
	extra = strings.TrimSpace(extra)
	if extra == "" {
		return base
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return extra
	}
	return base + "\n\n" + extra
}

var workspaceTools = []chat.ToolDefinition{
	{
		Name:        "ls",
		Description: "List directory entries sorted alphabetically (directories end with '/'). Path may be workspace-relative, absolute, or start with ~/.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":  map[string]any{"type": "string", "description": "Directory path (default '.')"},
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": lsMaxLimit, "description": "Maximum entries (default 150)"},
			},
		},
	},
	{
		Name:        "find",
		Description: "Find files by glob pattern (e.g. '*.go', 'internal/**/*.go'). Respects .gitignore. Path may be absolute or start with ~/.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pattern": map[string]any{"type": "string", "description": "Glob pattern; without '/' matches file names at any depth"},
				"path":    map[string]any{"type": "string", "description": "Directory to search (default '.')"},
				"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": findMaxLimit, "description": "Maximum results (default 100)"},
			},
			"required": []string{"pattern"},
		},
	},
	{
		Name:        "grep",
		Description: "Search UTF-8 text files for a regex or literal pattern. Returns path:line:text. Respects .gitignore. Path may be absolute or start with ~/.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pattern":     map[string]any{"type": "string", "description": "Regex or literal search pattern"},
				"path":        map[string]any{"type": "string", "description": "File or directory to search (default '.')"},
				"glob":        map[string]any{"type": "string", "description": "Optional file filter glob, e.g. '*.go'"},
				"ignore_case": map[string]any{"type": "boolean", "description": "Case-insensitive search"},
				"literal":     map[string]any{"type": "boolean", "description": "Treat pattern as literal text"},
				"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": grepMaxLimit, "description": "Maximum matches (default 50)"},
			},
			"required": []string{"pattern"},
		},
	},
	{
		Name:        "read",
		Description: "Read a UTF-8 text file (with 1-based line numbers) or a PNG/JPEG image. Path may be workspace-relative, absolute, or start with ~/. Use offset and limit for large text files. A directory path returns a limited listing; prefer ls for directories.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":   map[string]any{"type": "string", "description": "Text file or PNG/JPEG path; relative, absolute, or ~/"},
				"offset": map[string]any{"type": "integer", "minimum": 1, "description": "1-based first line for text files (default 1)"},
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": readMaxLines, "description": "Maximum lines for text files (default 200)"},
			},
			"required": []string{"path"},
		},
	},
}

func workspaceSystemPrompt(base string, semantic, webSearch, readOutside bool) string {
	cwd := "."
	if dir, err := os.Getwd(); err == nil && dir != "" {
		cwd = filepath.ToSlash(clean(dir))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are a read-only local files assistant working from %s.\n", cwd)
	if top := workspaceTopLevel(32); top != "" {
		fmt.Fprintf(&b, "Top-level entries: %s\n", top)
	}
	tools := "ls, find, grep, read"
	if semantic {
		tools += ", semantic_search"
	}
	if webSearch {
		tools += ", web_search"
	}
	fmt.Fprintf(&b, "Tools: %s.\n", tools)
	if semantic {
		b.WriteString("For questions about this workspace, its code, or its files, call semantic_search before grep, find, or read. Hoshi may already have put one XERJ result in <workspace_index>; treat that block as retrieval, confirm the files with read, and call semantic_search again when it misses the behavior you need. Use grep only after semantic_search, or immediately when you already have an exact symbol, path, or error string. If the user mentions XERJ or the project index, semantic_search is mandatory.")
	} else {
		b.WriteString("For questions about this workspace or its files, inspect layout with ls or find, locate symbols or text with grep, and read relevant sections with read.")
	}
	if webSearch {
		b.WriteString(" For current events, external documentation, package versions, or facts that are not in local files, call web_search.")
	}
	if readOutside {
		b.WriteString(" You can also inspect other local directories read-only by passing an absolute path or a ~/ path. Do not claim files are unavailable without checking them.")
	}
	b.WriteString(" When multiple files or searches are needed, issue tool calls in parallel in a single turn. Never guess file contents. Do not claim to modify files. For general chat unrelated to files, answer directly without calling tools.")
	if label, content := discoverProjectContext(); content != "" {
		fmt.Fprintf(&b, "\n\n<project_context path=%q>\n%s\n</project_context>", label, content)
	}
	return appendSystemInstruction(base, b.String())
}

// discoverProjectContext locates the nearest AGENTS.md or CLAUDE.md in the
// current workspace (up to the enclosing git root), bounded to projectContextMaxBytes.
func discoverProjectContext() (string, string) {
	cwd, err := os.Getwd()
	if err != nil || cwd == "" {
		return "", ""
	}
	return discoverProjectContextFrom(cwd)
}

func discoverProjectContextFrom(start string) (string, string) {
	home, _ := os.UserHomeDir()
	absHome, _ := filepath.Abs(home)
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", ""
	}
	for depth := 0; depth < 5; depth++ {
		for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
			candidate := filepath.Join(dir, name)
			info, err := os.Stat(candidate)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			f, err := os.Open(candidate)
			if err != nil {
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(f, projectContextMaxBytes+1))
			f.Close()
			if readErr != nil || len(data) == 0 || bytes.IndexByte(data, 0) >= 0 {
				continue
			}
			truncated := len(data) > projectContextMaxBytes
			if truncated {
				data = data[:projectContextMaxBytes]
				for len(data) > 0 && !utf8.Valid(data) {
					data = data[:len(data)-1]
				}
				if nl := bytes.LastIndexByte(data, '\n'); nl > projectContextMaxBytes/2 {
					data = data[:nl]
				}
			}
			if !utf8.Valid(data) {
				continue
			}
			text := strings.TrimSpace(string(data))
			if text == "" {
				continue
			}
			if truncated {
				text += "\n[truncated]"
			}
			label := name
			if rel, err := filepath.Rel(start, candidate); err == nil && rel != "" {
				label = filepath.ToSlash(rel)
			}
			return label, text
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		if absHome != "" && dir == absHome {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", ""
}

func workspaceTopLevel(maxItems int) string {
	root, err := workspaceRoot()
	if err != nil {
		return ""
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	if maxItems <= 0 {
		maxItems = 32
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if deniedWorkspacePath(name) {
			continue
		}
		isDir := entry.IsDir()
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(filepath.Join(root, name))
			if err != nil {
				continue
			}
			rel, err := filepath.Rel(root, target)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || hasDeniedSegment(rel) {
				continue
			}
			if st, err := os.Stat(target); err == nil {
				isDir = st.IsDir()
			}
		}
		if isDir {
			name += "/"
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return ""
	}
	sort.Slice(names, func(i, j int) bool {
		li, lj := strings.ToLower(names[i]), strings.ToLower(names[j])
		if li != lj {
			return li < lj
		}
		return names[i] < names[j]
	})
	if len(names) > maxItems {
		extra := len(names) - maxItems
		names = append(names[:maxItems], fmt.Sprintf("+%d more", extra))
	}
	return strings.Join(names, ", ")
}

func formatToolCallSummary(call chat.ToolCall) string {
	switch call.Name {
	case "ls":
		var args lsArgs
		_ = decodeToolArgs(call.Arguments, &args)
		p := strings.TrimSpace(args.Path)
		if p == "" {
			p = "."
		}
		return "ls " + clean(p)
	case "find":
		var args findArgs
		_ = decodeToolArgs(call.Arguments, &args)
		s := "find " + clean(strings.TrimSpace(args.Pattern))
		if p := strings.TrimSpace(args.Path); p != "" && p != "." {
			s += " in " + clean(p)
		}
		return strings.TrimSpace(s)
	case "grep":
		var args grepArgs
		_ = decodeToolArgs(call.Arguments, &args)
		s := fmt.Sprintf("grep %q", clean(args.Pattern))
		if p := strings.TrimSpace(args.Path); p != "" && p != "." {
			s += " " + clean(p)
		}
		if g := strings.TrimSpace(args.Glob); g != "" {
			s += " (" + clean(g) + ")"
		}
		return s
	case "web_search":
		var args webSearchArgs
		_ = decodeToolArgs(call.Arguments, &args)
		q := clean(strings.TrimSpace(args.Query))
		if q == "" {
			return "web_search"
		}
		return fmt.Sprintf("web_search %q", q)
	case "semantic_search":
		var args semanticSearchArgs
		_ = decodeToolArgs(call.Arguments, &args)
		q := clean(strings.TrimSpace(args.Query))
		if q == "" {
			return "XERJ"
		}
		return fmt.Sprintf("XERJ %q", q)
	case "read", "read_file":
		var args readArgs
		_ = decodeToolArgs(call.Arguments, &args)
		p := clean(strings.TrimSpace(args.Path))
		if p == "" {
			return "read"
		}
		if args.Offset > 0 && args.Limit > 0 {
			return fmt.Sprintf("read %s:%d-%d", p, args.Offset, args.Offset+args.Limit-1)
		}
		if args.Offset > 0 {
			return fmt.Sprintf("read %s:%d+", p, args.Offset)
		}
		return "read " + p
	default:
		return clean(call.Name)
	}
}

func formatToolResultLine(call chat.ToolCall, elapsed time.Duration, out chat.ToolOutput, err error) string {
	summary := formatToolCallSummary(call)
	dur := formatToolDuration(elapsed)
	if err != nil {
		return fmt.Sprintf("✗ %s · %s · %s", summary, dur, clean(err.Error()))
	}
	if len(out.Images) > 0 {
		return fmt.Sprintf("✓ %s · %s · %s", summary, dur, clean(out.Text))
	}
	lines := strings.Count(out.Text, "\n")
	if lines > 0 {
		return fmt.Sprintf("✓ %s · %s · %dL", summary, dur, lines)
	}
	return fmt.Sprintf("✓ %s · %s", summary, dur)
}

func formatToolResultStyled(call chat.ToolCall, elapsed time.Duration, out chat.ToolOutput, err error, color bool) string {
	if !color {
		return "  " + formatToolResultLine(call, elapsed, out, err)
	}
	summary := formatToolCallSummary(call)
	toolName, rest, hasRest := strings.Cut(summary, " ")
	nameColor := "36"
	mark := "✓"
	if toolName == "XERJ" {
		nameColor = "35"
		mark = "✶"
	}
	nameStyled := "\x1b[" + nameColor + "m" + toolName + "\x1b[0m"
	if hasRest {
		nameStyled += " " + rest
	}
	dur := formatToolDuration(elapsed)
	if err != nil {
		return fmt.Sprintf("  \x1b[31m✗\x1b[0m %s  \x1b[90m%s\x1b[0m  \x1b[31m%s\x1b[0m", nameStyled, dur, clean(err.Error()))
	}
	markStyled := "\x1b[32m" + mark + "\x1b[0m"
	if toolName == "XERJ" {
		markStyled = "\x1b[35m" + mark + "\x1b[0m"
	}
	if len(out.Images) > 0 {
		return fmt.Sprintf("  %s %s  \x1b[90m%s · %s\x1b[0m", markStyled, nameStyled, clean(out.Text), dur)
	}
	lines := strings.Count(out.Text, "\n")
	if lines > 0 {
		return fmt.Sprintf("  %s %s  \x1b[90m%dL · %s\x1b[0m", markStyled, nameStyled, lines, dur)
	}
	return fmt.Sprintf("  %s %s  \x1b[90m%s\x1b[0m", markStyled, nameStyled, dur)
}

func formatToolDuration(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

var fullToolDispatchMu sync.Mutex

func (a *app) workspaceRichToolHandler(ctx context.Context, call chat.ToolCall) (chat.ToolOutput, error) {
	if a.cfg.Harness == store.HarnessFull {
		fullToolDispatchMu.Lock()
		defer fullToolDispatchMu.Unlock()
	}
	if a.cfg.Harness == store.HarnessChat {
		return chat.ToolOutput{}, errors.New("tools are disabled in chat harness")
	}
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	if call.Name == "write" || call.Name == "edit" || call.Name == "shell" {
		if a.cfg.Harness != store.HarnessFull {
			return chat.ToolOutput{}, errors.New("write and shell tools require the full harness")
		}
		text, err := fullToolHandlerWithApproval(ctx, call, a.authorizeFullTool)
		return chat.ToolOutput{Text: text}, err
	}
	if call.Name == "web_search" {
		text, err := a.runWebSearch(ctx, call.Arguments)
		return chat.ToolOutput{Text: text}, err
	}
	if call.Name == "semantic_search" {
		text, err := a.runSemanticSearch(ctx, call.Arguments)
		return chat.ToolOutput{Text: text}, err
	}
	if call.Name == "read" || call.Name == "read_file" {
		var args readArgs
		if err := decodeToolArgs(call.Arguments, &args); err == nil {
			if path, ok := normalizeLocalImagePath(args.Path); ok {
				return a.readImageTool(path)
			}
		}
	}
	limits := normalToolLimits
	limits.allowOutside = a.cfg.ReadOutside
	text, err := workspaceToolHandlerWithLimits(ctx, call, limits)
	return chat.ToolOutput{Text: text}, err
}

func (a *app) readImageTool(path string) (chat.ToolOutput, error) {
	if a.textOnly() {
		return chat.ToolOutput{}, errors.New("current model does not support images")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return chat.ToolOutput{}, errors.New("cannot resolve image path")
	}
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return chat.ToolOutput{}, errors.New("image file does not exist or cannot be resolved")
	}
	if hasDeniedSegment(resolved) {
		return chat.ToolOutput{}, errors.New("this path is not available to read-only tools")
	}
	img, err := images.Read(resolved, a.imageMaxEdge(), a.imageMaxBytes())
	if err != nil {
		return chat.ToolOutput{}, err
	}
	summary := fmt.Sprintf("Image: %s (%dx%d, %s, %.1f KiB)", img.Name, img.Width, img.Height, img.Format, float64(len(img.Data))/1024)
	return chat.ToolOutput{Text: summary, Images: []chat.Image{img}}, nil
}

func workspaceToolHandler(ctx context.Context, call chat.ToolCall) (string, error) {
	return workspaceToolHandlerWithLimits(ctx, call, normalToolLimits)
}

func workspaceToolHandlerWithLimits(ctx context.Context, call chat.ToolCall, limits toolLimits) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch call.Name {
	case "ls":
		return runLsTool(ctx, call.Arguments, limits)
	case "find":
		return runFindTool(ctx, call.Arguments, limits)
	case "grep":
		return runGrepTool(ctx, call.Arguments, limits)
	case "read", "read_file":
		return runReadTool(ctx, call.Arguments, limits)
	default:
		return "", fmt.Errorf("unsupported tool: %s", call.Name)
	}
}

func decodeToolArgs(raw string, dst any) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid JSON arguments")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("tool arguments must be a single JSON object")
	}
	return nil
}

func workspaceRoot() (string, error) {
	root, err := os.Getwd()
	if err != nil {
		return "", errors.New("cannot determine workspace directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", errors.New("cannot resolve workspace directory")
	}
	return root, nil
}

// resolveToolPath normalizes a user/model path (optional '@', './', '~', or an
// absolute path), resolves symlinks, and rejects denied path segments. Paths
// outside the workspace are allowed only when allowOutside is set; a relative
// path that lexically stays in the workspace but resolves outside via symlink
// is still rejected.
func resolveToolPath(root, raw string, allowRoot, allowOutside bool) (absPath, displayPath string, err error) {
	p := strings.TrimSpace(raw)
	p = strings.TrimPrefix(p, "@")
	p = strings.TrimSpace(p)
	p = expandPath(p)
	if p == "" || p == "." || p == "./" {
		if !allowRoot {
			return "", "", errors.New("path must point to a file inside the workspace")
		}
		return root, ".", nil
	}

	var candidate string
	if filepath.IsAbs(p) {
		candidate = filepath.Clean(p)
	} else {
		cleanRel := filepath.Clean(p)
		if cleanRel == "." {
			if !allowRoot {
				return "", "", errors.New("path must point to a file inside the workspace")
			}
			return root, ".", nil
		}
		if !allowOutside && (cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator))) {
			return "", "", errors.New("path must stay inside the workspace")
		}
		if hasDeniedSegment(cleanRel) {
			return "", "", errors.New("this path is not available to read-only tools")
		}
		candidate = filepath.Join(root, cleanRel)
	}

	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", errors.New("path does not exist or cannot be resolved")
	}
	inside := pathInside(root, resolved)
	if !inside && !allowOutside {
		return "", "", errors.New("path resolves outside the workspace")
	}
	if inside {
		rel, err := filepath.Rel(root, resolved)
		if err != nil {
			return "", "", errors.New("path does not exist or cannot be resolved")
		}
		if rel == "." {
			if !allowRoot {
				return "", "", errors.New("path must point to a file inside the workspace")
			}
			return resolved, ".", nil
		}
		if hasDeniedSegment(rel) {
			return "", "", errors.New("this path is not available to read-only tools")
		}
		return resolved, filepath.ToSlash(rel), nil
	}
	if pathInside(root, candidate) {
		return "", "", errors.New("path resolves outside the workspace")
	}
	if deniedExternalPath(resolved) || hasDeniedSegment(resolved) {
		return "", "", errors.New("this path is not available to read-only tools")
	}
	return resolved, filepath.ToSlash(resolved), nil
}

func deniedExternalPath(path string) bool {
	clean := filepath.Clean(path)
	for _, root := range []string{"/proc", "/sys", "/dev"} {
		if clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func pathInside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func hasDeniedSegment(relPath string) bool {
	for _, segment := range strings.Split(filepath.ToSlash(relPath), "/") {
		if segment != "" && segment != "." && deniedWorkspacePath(segment) {
			return true
		}
	}
	return false
}

type lsArgs struct {
	Path  string `json:"path,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

func runLsTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args lsArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("ls expects optional path and limit arguments")
	}
	if args.Limit < 0 {
		return "", errors.New("limit must be positive")
	}
	limit := args.Limit
	if limit == 0 {
		limit = limits.lsDefault
	}
	if limit > limits.lsMax {
		limit = limits.lsMax
	}
	root, err := workspaceRoot()
	if err != nil {
		return "", err
	}
	absDir, relDir, err := resolveToolPath(root, args.Path, true, limits.allowOutside)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return "", errors.New("cannot inspect directory")
	}
	if !info.IsDir() {
		return "", errors.New("path is not a directory")
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return "", errors.New("cannot read directory")
	}
	type item struct {
		name  string
		isDir bool
	}
	var visible []item
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		name := entry.Name()
		if deniedWorkspacePath(name) {
			continue
		}
		isDir := entry.IsDir()
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(filepath.Join(absDir, name))
			if err != nil || !allowedToolTarget(root, target, limits.allowOutside) {
				continue
			}
			if st, err := os.Stat(target); err == nil {
				isDir = st.IsDir()
			}
		}
		visible = append(visible, item{name: name, isDir: isDir})
	}
	sort.Slice(visible, func(i, j int) bool {
		li, lj := strings.ToLower(visible[i].name), strings.ToLower(visible[j].name)
		if li != lj {
			return li < lj
		}
		return visible[i].name < visible[j].name
	})
	if len(visible) == 0 {
		return fmt.Sprintf("Directory: %s\n(empty)\n", relDir), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Directory: %s\n", relDir)
	shown := 0
	for _, it := range visible {
		if shown >= limit {
			break
		}
		line := it.name
		if it.isDir {
			line += "/"
		}
		line += "\n"
		if out.Len()+len(line) > limits.lsChars {
			break
		}
		out.WriteString(line)
		shown++
	}
	if shown < len(visible) {
		fmt.Fprintf(&out, "[showing %d of %d entries; narrow with path or find]\n", shown, len(visible))
	}
	return out.String(), nil
}

type findArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

func runFindTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args findArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("find expects pattern and optional path and limit arguments")
	}
	if strings.TrimSpace(args.Pattern) == "" {
		return "", errors.New("find requires a non-empty pattern")
	}
	if args.Limit < 0 {
		return "", errors.New("limit must be positive")
	}
	limit := args.Limit
	if limit == 0 {
		limit = limits.findDefault
	}
	if limit > limits.findMax {
		limit = limits.findMax
	}
	matchGlob, err := compileGlob(args.Pattern)
	if err != nil {
		return "", errors.New("invalid glob pattern")
	}
	root, err := workspaceRoot()
	if err != nil {
		return "", err
	}
	absDir, relBase, err := resolveToolPath(root, args.Path, true, limits.allowOutside)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return "", errors.New("search path must be a directory")
	}
	anchor := root
	if !pathInside(root, absDir) {
		anchor = absDir
		relBase = "."
	}

	if out, ok := findWithRipgrep(ctx, anchor, absDir, matchGlob, limit, limits.findChars); ok {
		return out, nil
	}

	matcher := loadParentGitignores(anchor, absDir)
	var matches []string
	truncated := false
	errStop := errors.New("stop walk")

	walkErr := filepath.WalkDir(absDir, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return nil
		}
		if path == absDir {
			matcher.loadDir(absDir, relBase)
			return nil
		}
		name := d.Name()
		if deniedWorkspacePath(name) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relFromRoot, err := filepath.Rel(anchor, path)
		if err != nil {
			return nil
		}
		relRootSlash := filepath.ToSlash(relFromRoot)
		if matcher.ignored(relRootSlash, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			matcher.loadDir(path, relRootSlash)
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if !symlinkAllowed(anchor, path, limits.allowOutside) {
				return nil
			}
		}
		relFromBase, err := filepath.Rel(absDir, path)
		if err != nil {
			return nil
		}
		relBaseSlash := filepath.ToSlash(relFromBase)
		if matchGlob(relBaseSlash) || matchGlob(relRootSlash) {
			matches = append(matches, relRootSlash)
			if len(matches) >= limit {
				truncated = true
				return errStop
			}
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errStop) {
		return "", walkErr
	}
	if len(matches) == 0 {
		return "No files found matching pattern.\n", nil
	}
	sort.Strings(matches)
	var out strings.Builder
	shown := 0
	for _, m := range matches {
		line := m + "\n"
		if out.Len()+len(line) > limits.findChars {
			truncated = true
			break
		}
		out.WriteString(line)
		shown++
	}
	if truncated {
		fmt.Fprintf(&out, "[truncated at %d results; narrow pattern or path]\n", shown)
	}
	return out.String(), nil
}

type grepArgs struct {
	Pattern         string `json:"pattern"`
	Path            string `json:"path,omitempty"`
	Glob            string `json:"glob,omitempty"`
	IgnoreCase      bool   `json:"ignore_case,omitempty"`
	IgnoreCaseCamel bool   `json:"ignoreCase,omitempty"`
	Literal         bool   `json:"literal,omitempty"`
	Limit           int    `json:"limit,omitempty"`
}

func runGrepTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args grepArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("grep expects pattern and optional path, glob, ignore_case, literal, and limit arguments")
	}
	if args.Pattern == "" {
		return "", errors.New("grep requires a non-empty pattern")
	}
	if args.Limit < 0 {
		return "", errors.New("limit must be positive")
	}
	limit := args.Limit
	if limit == 0 {
		limit = limits.grepDefault
	}
	if limit > limits.grepMax {
		limit = limits.grepMax
	}
	expr := args.Pattern
	if args.Literal {
		expr = regexp.QuoteMeta(expr)
	}
	if args.IgnoreCase || args.IgnoreCaseCamel {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", fmt.Errorf("invalid search pattern: %v", err)
	}
	var matchGlob func(string) bool
	if strings.TrimSpace(args.Glob) != "" {
		matchGlob, err = compileGlob(args.Glob)
		if err != nil {
			return "", errors.New("invalid glob filter")
		}
	}
	root, err := workspaceRoot()
	if err != nil {
		return "", err
	}
	absTarget, relTarget, err := resolveToolPath(root, args.Path, true, limits.allowOutside)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absTarget)
	if err != nil {
		return "", errors.New("cannot inspect search path")
	}
	anchor := root
	ignoreBase := relTarget
	if !pathInside(root, absTarget) {
		if info.IsDir() {
			anchor = absTarget
			ignoreBase = "."
		} else {
			anchor = filepath.Dir(absTarget)
		}
	}

	if out, ok := grepWithRipgrep(ctx, anchor, absTarget, relTarget, info.IsDir(), args, limit, limits.grepChars, limits.grepLineChars); ok {
		return out, nil
	}

	var out strings.Builder
	matchCount := 0
	truncated := false
	errStop := errors.New("stop grep")

	searchFile := func(filePath, relRootSlash string) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		st, err := os.Stat(filePath)
		if err != nil || !st.Mode().IsRegular() || st.Size() > grepMaxFileBytes {
			return nil
		}
		f, err := os.Open(filePath)
		if err != nil {
			return nil
		}
		defer f.Close()

		reader := bufio.NewReaderSize(f, 32*1024)
		peek, _ := reader.Peek(min(8192, int(st.Size())))
		if bytes.IndexByte(peek, 0) >= 0 {
			return nil
		}

		lineNum := 0
		for {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			line, readErr := reader.ReadString('\n')
			if len(line) > 0 {
				lineNum++
				cleanLine := strings.TrimRight(line, "\r\n")
				if re.MatchString(cleanLine) {
					formatted := fmt.Sprintf("%s:%d:%s\n", relRootSlash, lineNum, truncateRunes(cleanLine, limits.grepLineChars))
					if out.Len()+len(formatted) > limits.grepChars {
						truncated = true
						return errStop
					}
					out.WriteString(formatted)
					matchCount++
					if matchCount >= limit {
						truncated = true
						return errStop
					}
				}
			}
			if readErr != nil {
				break
			}
		}
		return nil
	}

	if !info.IsDir() {
		if err := searchFile(absTarget, relTarget); err != nil && !errors.Is(err, errStop) {
			return "", err
		}
	} else {
		matcher := loadParentGitignores(anchor, absTarget)
		walkErr := filepath.WalkDir(absTarget, func(path string, d fs.DirEntry, err error) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				return nil
			}
			if path == absTarget {
				matcher.loadDir(absTarget, ignoreBase)
				return nil
			}
			name := d.Name()
			if deniedWorkspacePath(name) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			relFromRoot, err := filepath.Rel(anchor, path)
			if err != nil {
				return nil
			}
			relRootSlash := filepath.ToSlash(relFromRoot)
			if matcher.ignored(relRootSlash, d.IsDir()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				matcher.loadDir(path, relRootSlash)
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				if !symlinkAllowed(anchor, path, limits.allowOutside) {
					return nil
				}
			}
			if matchGlob != nil {
				relFromBase, err := filepath.Rel(absTarget, path)
				if err != nil {
					return nil
				}
				relBaseSlash := filepath.ToSlash(relFromBase)
				if !matchGlob(relBaseSlash) && !matchGlob(relRootSlash) {
					return nil
				}
			}
			return searchFile(path, relRootSlash)
		})
		if walkErr != nil && !errors.Is(walkErr, errStop) {
			return "", walkErr
		}
	}

	if matchCount == 0 {
		return "No matches found.\n", nil
	}
	if truncated {
		fmt.Fprintf(&out, "[truncated at %d matches; narrow path, glob, or pattern]\n", matchCount)
	}
	return out.String(), nil
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func runReadTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args readArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("read expects path and optional offset and limit arguments")
	}
	if strings.TrimSpace(args.Path) == "" {
		return "", errors.New("read requires a path")
	}
	if args.Offset < 0 || args.Limit < 0 {
		return "", errors.New("offset and limit must be positive")
	}
	if args.Offset == 0 {
		args.Offset = 1
	}
	if args.Limit == 0 {
		args.Limit = limits.readDefault
	}
	if args.Limit > limits.readMax {
		args.Limit = limits.readMax
	}
	root, err := workspaceRoot()
	if err != nil {
		return "", err
	}
	absPath, relSlash, err := resolveToolPath(root, args.Path, true, limits.allowOutside)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", errors.New("cannot open file")
	}
	if info.IsDir() {
		raw, _ := json.Marshal(lsArgs{Path: relSlash})
		listing, err := runLsTool(ctx, string(raw), limits)
		if err != nil {
			return "", err
		}
		return "read target is a directory; showing entries instead. Prefer ls for directories.\n" + listing, nil
	}
	file, err := os.Open(absPath)
	if err != nil {
		return "", errors.New("cannot open file")
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("read only reads regular files")
	}

	reader := bufio.NewReaderSize(io.LimitReader(file, readMaxScanBytes+1), 32*1024)
	peekLen := 8192
	if info.Size() < int64(peekLen) {
		peekLen = int(info.Size())
	}
	if peekLen > 0 {
		peek, _ := reader.Peek(peekLen)
		if bytes.IndexByte(peek, 0) >= 0 || !validUTF8Prefix(peek) {
			return "", errors.New("read only returns UTF-8 text files")
		}
	}

	var body strings.Builder
	var scannedBytes int64
	lineNum := 0
	shownStart := 0
	shownEnd := 0
	charTruncated := false
	hasMore := false
	totalLines := 0
	countTotal := info.Size() <= readCountMaxSize

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		rawLine, readErr := reader.ReadString('\n')
		scannedBytes += int64(len(rawLine))
		if scannedBytes > readMaxScanBytes {
			return "", errors.New("reached maximum scan size before requested offset")
		}
		if len(rawLine) > 0 {
			lineNum++
			if !utf8.ValidString(rawLine) || strings.IndexByte(rawLine, 0) >= 0 {
				return "", errors.New("read only returns UTF-8 text files")
			}
			if lineNum >= args.Offset && !charTruncated && (shownEnd == 0 || lineNum < args.Offset+args.Limit) {
				text := strings.TrimRight(rawLine, "\r\n")
				formatted := fmt.Sprintf("%5d  %s\n", lineNum, text)
				if body.Len() > 0 && body.Len()+len(formatted) > limits.readChars {
					charTruncated = true
					hasMore = true
				} else {
					if body.Len()+len(formatted) > limits.readChars {
						formatted = fmt.Sprintf("%5d  %s\n", lineNum, truncateRunes(text, limits.readChars-32))
						charTruncated = true
					}
					if shownStart == 0 {
						shownStart = lineNum
					}
					shownEnd = lineNum
					body.WriteString(formatted)
				}
			} else if lineNum >= args.Offset {
				hasMore = true
				if !countTotal {
					break
				}
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return "", errors.New("cannot read file")
			}
			break
		}
	}
	if countTotal {
		totalLines = lineNum
	}

	if lineNum == 0 {
		return fmt.Sprintf("File: %s (empty)\n", relSlash), nil
	}
	if shownStart == 0 {
		return "", fmt.Errorf("offset %d is past the end of the file (%d lines)", args.Offset, lineNum)
	}

	var out strings.Builder
	if countTotal {
		fmt.Fprintf(&out, "File: %s (lines %d-%d of %d)\n", relSlash, shownStart, shownEnd, totalLines)
	} else {
		fmt.Fprintf(&out, "File: %s (lines %d-%d, %.1f MiB)\n", relSlash, shownStart, shownEnd, float64(info.Size())/(1<<20))
	}
	out.WriteString(body.String())
	if charTruncated && hasMore {
		fmt.Fprintf(&out, "[output truncated; call read with offset=%d to continue]\n", shownEnd+1)
	} else if charTruncated {
		out.WriteString("[line truncated to fit output limit]\n")
	} else if hasMore {
		fmt.Fprintf(&out, "[more lines available; call read with offset=%d to continue]\n", shownEnd+1)
	}
	return out.String(), nil
}

func loadParentGitignores(root, absTarget string) *gitignoreMatcher {
	m := &gitignoreMatcher{}
	rel, err := filepath.Rel(root, absTarget)
	if err != nil || rel == "." {
		return m
	}
	// Load root .gitignore and intermediate parent directories above absTarget.
	m.loadDir(root, "")
	parts := strings.Split(filepath.ToSlash(rel), "/")
	curAbs := root
	curRel := ""
	for i := 0; i < len(parts)-1; i++ {
		curAbs = filepath.Join(curAbs, parts[i])
		if curRel == "" {
			curRel = parts[i]
		} else {
			curRel += "/" + parts[i]
		}
		m.loadDir(curAbs, curRel)
	}
	return m
}

func allowedToolTarget(root, target string, allowOutside bool) bool {
	if pathInside(root, target) {
		rel, err := filepath.Rel(root, target)
		if err != nil {
			return false
		}
		return !hasDeniedSegment(rel)
	}
	if !allowOutside {
		return false
	}
	return !deniedExternalPath(target) && !hasDeniedSegment(target)
}

func symlinkAllowed(anchor, path string, allowOutside bool) bool {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return allowedToolTarget(anchor, target, allowOutside)
}

// validUTF8Prefix validates a byte slice that may have been cut mid-rune at the end.
func validUTF8Prefix(b []byte) bool {
	// Trim up to 3 trailing incomplete UTF-8 continuation bytes.
	trim := 0
	for len(b) > 0 && trim < 3 && !utf8.Valid(b) {
		b = b[:len(b)-1]
		trim++
	}
	return utf8.Valid(b)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "…"
}

func deniedWorkspacePath(name string) bool {
	lower := strings.ToLower(name)
	if lower == ".git" || lower == ".ssh" || lower == ".aws" || lower == ".gnupg" || lower == ".kube" || lower == "secrets" || lower == "age.key" || lower == "id_rsa" || lower == "id_ed25519" {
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
