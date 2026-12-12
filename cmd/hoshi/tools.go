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
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/images"
	pisession "github.com/iamcheyan/hoshi/internal/session"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/theme"
	"golang.org/x/text/collate"
	textunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

const (
	readDefaultLimit = 2000

	readMaxChars = 50 << 10

	lsDefaultLimit = 500

	lsMaxChars = 50 << 10

	findDefaultLimit = 1000

	findMaxChars = 50 << 10

	grepDefaultLimit = 100

	grepMaxFileBytes = 1 << 40
	grepMaxLineChars = 500
	grepMaxChars     = 50 << 10

	projectContextMaxBytes = 6 << 10
)

type toolLimits struct {
	readDefault, readChars int
	lsDefault, lsChars     int
	findDefault, findChars int
	grepDefault, grepChars int
	grepLineChars          int
	allowOutside           bool
}

var normalToolLimits = toolLimits{
	readDefault: readDefaultLimit, readChars: readMaxChars,
	lsDefault: lsDefaultLimit, lsChars: lsMaxChars,
	findDefault: findDefaultLimit, findChars: findMaxChars,
	grepDefault: grepDefaultLimit, grepChars: grepMaxChars,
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
				"limit": map[string]any{"type": "number", "description": "Maximum entries (default 500)"},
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
				"limit":   map[string]any{"type": "number", "description": "Maximum results (default 1000)"},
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
				"ignoreCase":  map[string]any{"type": "boolean", "description": "Case-insensitive search"},
				"literal":     map[string]any{"type": "boolean", "description": "Treat pattern as literal text"},
				"context":     map[string]any{"type": "number", "description": "Number of context lines around matches"},
				"limit":       map[string]any{"type": "number", "description": "Maximum matches (default 100)"},
			},
			"required": []string{"pattern"},
		},
	},
	{
		Name:        "read",
		Description: "Read a UTF-8 text file or a supported image. Path may be workspace-relative, absolute, or start with ~/. Use offset and limit for large text files.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":   map[string]any{"type": "string", "description": "Text file or PNG/JPEG path; relative, absolute, or ~/"},
				"offset": map[string]any{"type": "number", "description": "1-based first line for text files (default 1)"},
				"limit":  map[string]any{"type": "number", "description": "Maximum lines for text files (default 2000)"},
			},
			"required": []string{"path"},
		},
	},
}

func workspaceSystemPrompt(base string, availableTools []string, semantic, webSearch, readOutside bool) string {
	cwd := "."
	if dir, err := os.Getwd(); err == nil && dir != "" {
		cwd = filepath.ToSlash(clean(dir))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are a read-only local files assistant working from %s.\n", cwd)
	if top := workspaceTopLevel(32); top != "" {
		fmt.Fprintf(&b, "Top-level entries: %s\n", top)
	}
	toolSet := make(map[string]bool, len(availableTools))
	for _, name := range availableTools {
		toolSet[name] = true
	}
	tools := strings.Join(availableTools, ", ")
	fmt.Fprintf(&b, "Tools: %s.\n", tools)
	if semantic && toolSet[semanticSearchTool.Name] {
		b.WriteString("For questions about this workspace, call semantic_search first. Verify its results with read when that tool is available. If the user mentions XERJ or the project index, semantic_search is mandatory.")
	} else {
		var guidance []string
		if toolSet["ls"] || toolSet["find"] {
			guidance = append(guidance, "inspect the workspace layout with the available ls or find tools")
		}
		if toolSet["grep"] {
			guidance = append(guidance, "locate relevant symbols or text with grep")
		}
		if toolSet["read"] {
			guidance = append(guidance, "read relevant file sections")
		}
		if len(guidance) == 0 {
			b.WriteString("No workspace tools are enabled. Answer from the conversation and ask for files or access when needed.")
		} else {
			b.WriteString("For questions about this workspace, " + strings.Join(guidance, ", and ") + ".")
		}
	}
	if webSearch {
		b.WriteString(" For current events, external documentation, package versions, or facts that are not in local files, call web_search.")
	}
	if readOutside {
		b.WriteString(" You can also inspect other local directories read-only by passing an absolute path or a ~/ path. Do not claim files are unavailable without checking them.")
	}
	b.WriteString(" When multiple files or searches are needed, issue tool calls in parallel in a single turn. Never guess file contents. Do not claim to modify files. For general chat unrelated to files, answer directly without calling tools.")
	if project := projectContextPrompt(); project != "" {
		b.WriteString("\n\n" + project)
	}
	return appendSystemInstruction(base, b.String())
}

type projectContextFile struct{ path, text string }

func readProjectContext(dir string) projectContextFile {
	for _, name := range []string{"AGENTS.override.md", "AGENTS.md", "AGENTS.MD", "CLAUDE.md", "CLAUDE.MD"} {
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
		return projectContextFile{path: candidate, text: text}
	}
	return projectContextFile{}
}

func discoverProjectContextFrom(start string) []projectContextFile {
	dir, err := filepath.Abs(start)
	if err != nil {
		return nil
	}
	var files []projectContextFile
	seen := map[string]bool{}
	if global := readProjectContext(pisession.AgentDir()); global.path != "" {
		files = append(files, global)
		seen[global.path] = true
	}
	var ancestors []projectContextFile
	for {
		if file := readProjectContext(dir); file.path != "" && !seen[file.path] {
			ancestors = append(ancestors, file)
			seen[file.path] = true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		files = append(files, ancestors[i])
	}
	return files
}

func projectContextPrompt() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, file := range discoverProjectContextFrom(cwd) {
		fmt.Fprintf(&b, "\n\n<project_context path=%q>\n%s\n</project_context>", file.path, file.text)
	}
	return strings.TrimSpace(b.String())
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
		isDir := entry.IsDir()
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(filepath.Join(root, name))
			if err != nil {
				continue
			}
			rel, err := filepath.Rel(root, target)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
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
	case "shell", "bash":
		var args struct {
			Command string `json:"command"`
		}
		_ = decodeToolArgs(call.Arguments, &args)
		if command := strings.TrimSpace(args.Command); command != "" {
			return "$ " + clean(command)
		}
		return "$"
	case "write", "edit":
		var args struct {
			Path string `json:"path"`
		}
		_ = decodeToolArgs(call.Arguments, &args)
		if path := strings.TrimSpace(args.Path); path != "" {
			return call.Name + " " + clean(path)
		}
		return clean(call.Name)
	case "read", "read_file":
		var args readArgs
		_ = decodeToolArgs(call.Arguments, &args)
		p := clean(strings.TrimSpace(args.Path))
		if p == "" {
			return "read"
		}
		if args.Offset != nil || args.Limit != nil {
			start := float64(1)
			if args.Offset != nil && *args.Offset > 0 {
				start = *args.Offset
			}
			if args.Limit != nil && *args.Limit > 0 {
				return fmt.Sprintf("read %s:%g-%g", p, start, start+*args.Limit-1)
			}
			return fmt.Sprintf("read %s:%g+", p, start)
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
	pal := theme.Current()
	nameColor := pal.Tool
	mark := "✓"
	if toolName == "XERJ" {
		nameColor = pal.ToolAccent
		mark = "✶"
	}
	nameStyled := "\x1b[" + nameColor + "m" + toolName + "\x1b[0m"
	if hasRest {
		nameStyled += " " + rest
	}
	dur := formatToolDuration(elapsed)
	if err != nil {
		return fmt.Sprintf("  \x1b["+pal.Error+"m✗\x1b[0m %s  \x1b["+pal.Muted+"m%s\x1b[0m  \x1b["+pal.Error+"m%s\x1b[0m", nameStyled, dur, clean(err.Error()))
	}
	markStyled := "\x1b[" + pal.Success + "m" + mark + "\x1b[0m"
	if toolName == "XERJ" {
		markStyled = "\x1b[" + pal.ToolAccent + "m" + mark + "\x1b[0m"
	}
	if len(out.Images) > 0 {
		return fmt.Sprintf("  %s %s  \x1b["+pal.Muted+"m%s · %s\x1b[0m", markStyled, nameStyled, clean(out.Text), dur)
	}
	lines := strings.Count(out.Text, "\n")
	if lines > 0 {
		return fmt.Sprintf("  %s %s  \x1b["+pal.Muted+"m%dL · %s\x1b[0m", markStyled, nameStyled, lines, dur)
	}
	return fmt.Sprintf("  %s %s  \x1b["+pal.Muted+"m%s\x1b[0m", markStyled, nameStyled, dur)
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
	return a.workspaceRichToolHandlerWithUpdates(ctx, call, nil)
}

func (a *app) workspaceRichToolHandlerWithUpdates(ctx context.Context, call chat.ToolCall, update func(chat.ToolOutput)) (chat.ToolOutput, error) {
	if call.Name == "bash" {
		call.Name = "shell"
	}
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
		return fullToolHandlerWithProgress(ctx, call, a.authorizeFullTool, update)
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
			if err := ctx.Err(); err != nil {
				return chat.ToolOutput{}, err
			}
			if root, err := workspaceRoot(); err == nil {
				if resolved, _, err := resolveToolPath(root, args.Path, false, a.cfg.ReadOutside); err == nil {
					if mime := images.ImageMIME(resolved); mime != "" {
						return a.readImageTool(resolved, mime)
					}
				}
			}
		}
	}
	limits := normalToolLimits
	limits.allowOutside = a.cfg.ReadOutside
	text, err := workspaceToolHandlerWithLimits(ctx, call, limits)
	return chat.ToolOutput{Text: text}, err
}

func formatToolCardArguments(call chat.ToolCall) string {
	var value any
	if err := json.Unmarshal([]byte(call.Arguments), &value); err != nil {
		return clean(call.Arguments)
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return clean(call.Arguments)
	}
	return clean(string(data))
}

func (a *app) readImageTool(path, mime string) (chat.ToolOutput, error) {
	if a.cfg.PiRun.BlockImages() {
		return chat.ToolOutput{Text: "Image reading is disabled."}, nil
	}
	resize := a.cfg.PiRun.Images.AutoResize == nil || *a.cfg.PiRun.Images.AutoResize
	options := a.imageResizeOptions()
	if !resize {
		// Keep source dimensions within the wire's hard edge and byte limits.
		options.MaxWidth, options.MaxHeight, options.MaxBase64Bytes = 8000, 8000, 0
	}
	img, original, resized, err := images.ReadToolImageWithOptions(path, options, resize)
	if err != nil {
		if errors.Is(err, images.ErrImageRead) {
			return chat.ToolOutput{}, err
		}
		message := "[Image omitted: could not be resized below the inline image size limit.]"
		if mime == "image/bmp" && errors.Is(err, images.ErrImageConvert) {
			message = "[Image omitted: could not be converted to a supported inline image format.]"
		} else if !resize {
			message = "[Image omitted: it exceeds the inline image size limit and automatic resizing is disabled.]"
		}
		return chat.ToolOutput{Text: "Read image file [" + mime + "]\n" + message}, nil
	}
	outputMIME := "image/" + img.Format
	out := chat.ToolOutput{Text: "Read image file [" + outputMIME + "]"}
	if mime != outputMIME && (mime == "image/bmp" || !resized) {
		out.Text += fmt.Sprintf("\n[Image converted from %s to %s.]", mime, outputMIME)
	}
	if resized {
		out.Text += fmt.Sprintf("\n[Image: original %dx%d, displayed at %dx%d. Multiply coordinates by %.2f to map to original image.]", original.X, original.Y, img.Width, img.Height, float64(original.X)/float64(img.Width))
	}
	if a.textOnly() {
		out.Details, _ = json.Marshal(map[string]string{"imageUnsupportedByModel": a.session.Model})
	}
	out.Images = []chat.Image{img}
	return out, nil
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
// absolute path) and resolves symlinks. Paths
// outside the workspace are allowed only when allowOutside is set; a relative
// path that lexically stays in the workspace but resolves outside via symlink
// is still rejected.
func resolveToolPath(root, raw string, allowRoot, allowOutside bool) (absPath, displayPath string, err error) {
	p := strings.TrimSpace(normalizePiPathSpaces(raw))
	p = strings.TrimPrefix(p, "@")
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "file://") {
		uri, parseErr := url.Parse(p)
		if parseErr != nil || uri.Scheme != "file" || (uri.Host != "" && uri.Host != "localhost") {
			return "", "", errors.New("invalid file URL")
		}
		p = filepath.FromSlash(uri.Path)
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '\\' && p[2] == ':' {
			p = p[1:]
		}
	}
	if p == "~" {
		p = "~/"
	}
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
		candidate = filepath.Join(root, cleanRel)
	}

	resolved, err := resolvePiPathVariant(candidate)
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
		return resolved, filepath.ToSlash(rel), nil
	}
	if pathInside(root, candidate) {
		return "", "", errors.New("path resolves outside the workspace")
	}
	return resolved, filepath.ToSlash(resolved), nil
}

func resolvePiPathVariant(candidate string) (string, error) {
	variants := []string{
		candidate,
		strings.NewReplacer(" AM.", " AM.", " PM.", " PM.", " am.", " am.", " pm.", " pm.").Replace(candidate),
		norm.NFD.String(candidate),
		strings.ReplaceAll(candidate, "'", "’"),
		strings.ReplaceAll(norm.NFD.String(candidate), "'", "’"),
	}
	var lastErr error
	for _, variant := range variants {
		resolved, err := filepath.EvalSymlinks(variant)
		if err == nil {
			return resolved, nil
		}
		lastErr = err
	}
	return "", lastErr
}

func normalizePiPathSpaces(path string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\u00a0', '\u2000', '\u2001', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2007', '\u2008', '\u2009', '\u200a', '\u202f', '\u205f', '\u3000':
			return ' '
		default:
			return r
		}
	}, path)
}

func pathInside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

type lsArgs struct {
	Path  string   `json:"path,omitempty"`
	Limit *float64 `json:"limit,omitempty"`
}

func runLsTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args lsArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("ls expects optional path and limit arguments")
	}
	limit := piToolLimit(args.Limit, limits.lsDefault)
	root, err := workspaceRoot()
	if err != nil {
		return "", err
	}
	absDir, _, err := resolveToolPath(root, args.Path, true, limits.allowOutside)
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
		entryPath := filepath.Join(absDir, name)
		statPath := entryPath
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(entryPath)
			if err != nil || !allowedToolTarget(root, target, limits.allowOutside) {
				continue
			}
			statPath = target
		}
		st, err := os.Stat(statPath)
		if err != nil {
			continue
		}
		isDir := st.IsDir()
		visible = append(visible, item{name: name, isDir: isDir})
	}
	collator := collate.New(language.Und, collate.IgnoreCase)
	sort.Slice(visible, func(i, j int) bool {
		if order := collator.CompareString(visible[i].name, visible[j].name); order != 0 {
			return order < 0
		}
		return visible[i].name < visible[j].name
	})
	if len(visible) == 0 {
		return "(empty directory)", nil
	}
	var notices []string
	if len(visible) > limit {
		visible = visible[:limit]
		notices = append(notices, fmt.Sprintf("%d entries limit reached. Use limit=%d for more", limit, limit*2))
	}
	rows := make([]string, 0, len(visible))
	for _, entry := range visible {
		name := entry.name
		if entry.isDir {
			name += "/"
		}
		rows = append(rows, name)
	}
	return formatPiToolLines(rows, notices, limits.lsChars), nil
}

func piToolLimit(limit *float64, fallback int) int {
	if limit == nil {
		return fallback
	}
	// Leave room for the continuation hint's doubled limit.
	return int(min(max(1, *limit), float64(math.MaxInt/2-1)))
}

func formatPiToolLines(rows, notices []string, maxBytes int) string {
	return formatPiToolLinesWithFinalNotice(rows, notices, maxBytes, "")
}

func formatPiToolLinesWithFinalNotice(rows, notices []string, maxBytes int, finalNotice string) string {
	size := 0
	for i, row := range rows {
		size += len(row)
		if i > 0 {
			size++
		}
		if size > maxBytes {
			rows = rows[:i]
			notices = append(notices, piByteSize(maxBytes)+" limit reached")
			break
		}
	}
	if finalNotice != "" {
		notices = append(notices, finalNotice)
	}
	output := strings.Join(rows, "\n")
	if len(notices) > 0 {
		output += "\n\n[" + strings.Join(notices, ". ") + "]"
	}
	return output
}

type findArgs struct {
	Pattern string   `json:"pattern"`
	Path    string   `json:"path,omitempty"`
	Limit   *float64 `json:"limit,omitempty"`
}

func runFindTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args findArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("find expects pattern and optional path and limit arguments")
	}
	if strings.TrimSpace(args.Pattern) == "" {
		return "", errors.New("find requires a non-empty pattern")
	}
	limit := piToolLimit(args.Limit, limits.findDefault)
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

	if out, ok := findWithFD(ctx, anchor, absDir, args.Pattern, limit, limits.findChars, limits.allowOutside); ok {
		return out, nil
	}
	matchGlob, err := compileFindGlob(args.Pattern)
	if err != nil {
		return "", errors.New("invalid glob pattern")
	}

	if filepath.IsAbs(args.Pattern) {
		absoluteMatch := matchGlob
		matchGlob = func(relative string) bool {
			return absoluteMatch(filepath.ToSlash(filepath.Join(absDir, filepath.FromSlash(relative))))
		}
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
		relFromRoot, err := filepath.Rel(anchor, path)
		if err != nil {
			return nil
		}
		relRootSlash := filepath.ToSlash(relFromRoot)
		if d.Name() == ".git" || matcher.ignored(relRootSlash, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			matcher.loadDir(path, relRootSlash)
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
		if matchGlob(relBaseSlash) {
			if d.IsDir() {
				relBaseSlash += "/"
			}
			matches = append(matches, relBaseSlash)
			if len(matches) > limit {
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
		return "No files found matching pattern", nil
	}
	sort.Strings(matches)
	if len(matches) > limit {
		matches = matches[:limit]
		truncated = true
	}
	shown := matches
	var notices []string
	if truncated {
		shown = matches[:min(len(matches), limit)]
		notices = append(notices, fmt.Sprintf("%d results limit reached. Use limit=%d for more, or refine pattern", limit, limit*2))
	}
	return formatPiToolLines(shown, notices, limits.findChars), nil
}

type grepArgs struct {
	Pattern         string   `json:"pattern"`
	Path            string   `json:"path,omitempty"`
	Glob            string   `json:"glob,omitempty"`
	IgnoreCase      bool     `json:"ignore_case,omitempty"`
	IgnoreCaseCamel bool     `json:"ignoreCase,omitempty"`
	Literal         bool     `json:"literal,omitempty"`
	Context         float64  `json:"context,omitempty"`
	Limit           *float64 `json:"limit,omitempty"`
}

// compilePiRegex translates the common Rust-regex shorthand classes to Unicode
// properties. Go's regexp package otherwise interprets \d and \w as ASCII,
// while Pi's ripgrep uses Unicode classes by default.
func compilePiRegex(pattern string) (*regexp.Regexp, error) {
	var translated strings.Builder
	translated.Grow(len(pattern))
	inClass, escaped := false, false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if escaped {
			escaped = false
			if !inClass {
				switch c {
				case 'd':
					translated.WriteString(`\p{Nd}`)
					continue
				case 'D':
					translated.WriteString(`\P{Nd}`)
					continue
				case 'w':
					translated.WriteString(`[\pL\pM\pN\p{Pc}\x{200C}\x{200D}]`)
					continue
				case 'W':
					translated.WriteString(`[^\pL\pM\pN\p{Pc}\x{200C}\x{200D}]`)
					continue
				case 's':
					translated.WriteString(`[\p{Z}\t-\r\x{85}]`)
					continue
				case 'S':
					translated.WriteString(`[^\p{Z}\t-\r\x{85}]`)
					continue
				}
			} else {
				switch c {
				case 'd':
					translated.WriteString(`\p{Nd}`)
					continue
				case 'D':
					translated.WriteString(`\P{Nd}`)
					continue
				case 'w':
					translated.WriteString(`\pL\pM\pN\p{Pc}\x{200C}\x{200D}`)
					continue
				}
			}
			translated.WriteByte('\\')
			translated.WriteByte(c)
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		}
		translated.WriteByte(c)
	}
	if escaped {
		translated.WriteByte('\\')
	}
	return regexp.Compile(translated.String())
}

// Keep fallback context memory bounded for unusually large requests.
func grepContextLines(value float64) int { return int(min(max(value, 0), 1000)) }

func runGrepTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args grepArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("grep expects pattern and optional path, glob, ignore_case, literal, and limit arguments")
	}
	if args.Pattern == "" {
		return "", errors.New("grep requires a non-empty pattern")
	}
	limit := piToolLimit(args.Limit, limits.grepDefault)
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

	if out, ran, err := grepWithRipgrep(ctx, absTarget, info.IsDir(), args, limit, limits.grepChars, limits.grepLineChars); ran {
		return out, err
	}
	expr := args.Pattern
	if args.Literal {
		expr = regexp.QuoteMeta(expr)
	}
	if args.IgnoreCase || args.IgnoreCaseCamel {
		expr = "(?i)" + expr
	}
	re, err := compilePiRegex(expr)
	if err != nil {
		return "", fmt.Errorf("invalid search pattern: %v", err)
	}
	var matchGlob func(string) bool
	if strings.TrimSpace(args.Glob) != "" {
		glob := strings.TrimSpace(args.Glob)
		negative := strings.HasPrefix(glob, "!")
		matchGlob, err = compileGlob(strings.TrimPrefix(glob, "!"))
		if err != nil {
			return "", errors.New("invalid glob filter")
		}
		if negative {
			positiveMatch := matchGlob
			matchGlob = func(path string) bool { return !positiveMatch(path) }
		}
	}

	var rows []string
	matchCount, outputBytes := 0, 0
	matchLimitReached, linesTruncated := false, false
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
		peek, _ := reader.Peek(int(min(8192, st.Size())))
		if bytes.IndexByte(peek, 0) >= 0 {
			return nil
		}

		lineNum := 0
		contextLimit := grepContextLines(args.Context)
		type contextLine struct {
			number int
			text   string
		}
		recent := make([]contextLine, 0, contextLimit+1)
		lastOutputLine := 0
		trailingContext := 0
		emit := func(item contextLine, matched bool) {
			separator := "-"
			if matched {
				separator = ":"
			}
			short := truncateGrepLine(item.text, limits.grepLineChars)
			linesTruncated = linesTruncated || short != item.text
			if outputBytes-1 <= limits.grepChars {
				row := fmt.Sprintf("%s%s%d%s %s", relRootSlash, separator, item.number, separator, short)
				rows = append(rows, row)
				outputBytes += len(row) + 1
			}
			lastOutputLine = item.number
		}

		for {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			line, readErr := reader.ReadString('\n')
			if len(line) > 0 {
				lineNum++
				cleanLine := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
				item := contextLine{number: lineNum, text: cleanLine}
				matched := re.MatchString(cleanLine)
				if matched && matchCount == limit {
					matchLimitReached = true
					if trailingContext == 0 {
						return errStop
					}
					// Further matches inside the last allowed match's window are context.
					matched = false
				}
				if matched {
					if contextLimit > 0 {
						for _, previous := range recent {
							if previous.number > lastOutputLine && previous.number >= lineNum-contextLimit {
								emit(previous, false)
							}
						}
					}
					emit(item, true)
					matchCount++
					trailingContext = contextLimit
				} else if trailingContext > 0 {
					emit(item, false)
					trailingContext--
					if trailingContext == 0 && matchLimitReached {
						return errStop
					}
				}
				if contextLimit > 0 {
					recent = append(recent, item)
					if len(recent) > contextLimit {
						recent = recent[1:]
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
		if err := searchFile(absTarget, filepath.Base(absTarget)); err != nil && !errors.Is(err, errStop) {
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
			relFromRoot, err := filepath.Rel(anchor, path)
			if err != nil {
				return nil
			}
			relRootSlash := filepath.ToSlash(relFromRoot)
			if d.Name() == ".git" || matcher.ignored(relRootSlash, d.IsDir()) {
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
				if !matchGlob(relBaseSlash) {
					return nil
				}
			}
			relFromBase, err := filepath.Rel(absTarget, path)
			if err != nil {
				return nil
			}
			return searchFile(path, filepath.ToSlash(relFromBase))
		})
		if walkErr != nil && !errors.Is(walkErr, errStop) {
			return "", walkErr
		}
	}

	if matchCount == 0 {
		return "No matches found", nil
	}
	var notices []string
	if matchLimitReached {
		notices = append(notices, fmt.Sprintf("%d matches limit reached. Use limit=%d for more, or refine pattern", limit, limit*2))
	}
	return formatGrepRows(rows, notices, limits.grepChars, limits.grepLineChars, linesTruncated), nil
}

func truncateGrepLine(line string, maxUnits int) string {
	units := 0
	for i, r := range line {
		units++
		if r > 0xffff {
			units++
		}
		if units > maxUnits {
			return line[:i] + "... [truncated]"
		}
	}
	return line
}

func formatGrepRows(rows, notices []string, maxBytes, maxLineChars int, linesTruncated bool) string {
	byteCount := 0
	shown := rows[:0]
	for _, row := range rows {
		extra := len(row)
		if len(shown) > 0 {
			extra++
		}
		if byteCount+extra > maxBytes {
			notices = append(notices, piByteSize(maxBytes)+" limit reached")
			break
		}
		shown = append(shown, row)
		byteCount += extra
	}
	if linesTruncated {
		notices = append(notices, fmt.Sprintf("Some lines truncated to %d chars. Use read tool to see full lines", maxLineChars))
	}
	return formatPiToolLines(shown, notices, maxBytes)
}

type readArgs struct {
	Path   string   `json:"path"`
	Offset *float64 `json:"offset,omitempty"`
	Limit  *float64 `json:"limit,omitempty"`
}

func runReadTool(ctx context.Context, rawArgs string, limits toolLimits) (string, error) {
	var args readArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("read expects path and optional offset and limit arguments")
	}
	if strings.TrimSpace(args.Path) == "" {
		return "", errors.New("read requires a path")
	}
	root, err := workspaceRoot()
	if err != nil {
		return "", err
	}
	absPath, _, err := resolveToolPath(root, args.Path, true, limits.allowOutside)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", errors.New("cannot open file")
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("read only reads regular files")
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

	// Bound the read to the original size for ordinary files, even if they grow.
	var source io.Reader = file
	if info.Size() > 0 {
		source = io.LimitReader(file, info.Size())
	}
	reader := bufio.NewReader(textunicode.UTF8.NewDecoder().Reader(source))
	start := float64(0)
	if args.Offset != nil {
		start = max(0, *args.Offset-1)
	}
	startLine := int(min(start, float64(math.MaxInt/2)))
	var rows []string
	var line strings.Builder
	lineBytes, outputBytes, lines := 0, 0, 0
	lineHasBytes := false
	emptyAfterRows := -1
	firstLineBytes := 0
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk, err := reader.ReadSlice('\n')
		if bytes.IndexByte(chunk, 0) >= 0 {
			return "", errors.New("read only returns text files")
		}
		chunk = bytes.TrimSuffix(chunk, []byte("\n"))
		lineHasBytes = lineHasBytes || len(chunk) > 0
		storeLine := lines >= startLine && len(rows) < limits.readDefault && firstLineBytes == 0 && outputBytes <= limits.readChars
		if storeLine {
			lineBytes += len(chunk)
			if lineBytes <= limits.readChars {
				line.Write(chunk)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		if !lineHasBytes && lines == startLine+len(rows) {
			emptyAfterRows = lines
		}
		if storeLine {
			separator := 0
			if len(rows) > 0 {
				separator = 1
			}
			if outputBytes+separator+lineBytes <= limits.readChars {
				rows = append(rows, line.String())
				outputBytes += separator + lineBytes
			} else if len(rows) == 0 {
				firstLineBytes = lineBytes
			} else {
				// Keep counting lines without storing any text after the first overflow.
				outputBytes = limits.readChars + 1
			}
		}
		line.Reset()
		lineHasBytes = false
		lineBytes = 0
		lines++
		if errors.Is(err, io.EOF) {
			break
		}
	}
	if start >= float64(lines) {
		return "", fmt.Errorf("Offset %g is beyond end of file (%d lines total)", *args.Offset, lines)
	}
	end := lines
	if args.Limit != nil {
		endIndex := math.Trunc(min(float64(lines), start+*args.Limit))
		if endIndex < 0 {
			endIndex = max(0, float64(lines)+endIndex)
		}
		end = max(startLine, int(endIndex))
	}
	selected := end - startLine
	if selected > 0 && firstLineBytes > 0 {
		// Hoshi's default harness can only read whole lines through this tool.
		return fmt.Sprintf("[Line %d is %s, exceeds %s limit. Use offset=%d to continue with the next line.]", startLine+1, piByteSize(firstLineBytes), piByteSize(limits.readChars), startLine+2), nil
	}
	rows = rows[:min(selected, len(rows))]
	output := strings.Join(rows, "\n")
	shownEnd := startLine + len(rows)
	// The selected text can end in a newline even when the file continues.
	if shownEnd == end-1 && emptyAfterRows == shownEnd && len(output) < limits.readChars && len(rows) > 0 {
		output += "\n"
		shownEnd++
	}
	if shownEnd < end {
		cap := ""
		if len(rows) < limits.readDefault {
			cap = " (" + piByteSize(limits.readChars) + " limit)"
		}
		return fmt.Sprintf("%s\n\n[Showing lines %d-%d of %d%s. Use offset=%d to continue.]", output, startLine+1, shownEnd, lines, cap, shownEnd+1), nil
	}
	if end < lines {
		return fmt.Sprintf("%s\n\n[%d more lines in file. Use offset=%d to continue.]", output, lines-end, end+1), nil
	}
	return output, nil
}

func piByteSize(bytes int) string {
	switch {
	case bytes < 1024:
		return fmt.Sprintf("%dB", bytes)
	case bytes < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(bytes)/1024)
	default:
		return fmt.Sprintf("%.1fMB", float64(bytes)/(1024*1024))
	}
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
		return true
	}
	if !allowOutside {
		return false
	}
	return true
}

func symlinkAllowed(anchor, path string, allowOutside bool) bool {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return allowedToolTarget(anchor, target, allowOutside)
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

func hasDeniedSegment(relPath string) bool {
	for _, segment := range strings.Split(filepath.ToSlash(relPath), "/") {
		if segment != "" && segment != "." && deniedWorkspacePath(segment) {
			return true
		}
	}
	return false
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
