package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func chdirTempWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestReadToolSlicesNormalizesPathsAndEnforcesSecurity(t *testing.T) {
	root := chdirTempWorkspace(t)
	if err := os.WriteFile("README.md", []byte("# Hoshi\nsecond line\nthird line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".env", []byte("SECRET=value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".env.example", []byte("EXAMPLE=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("binary.dat", []byte{0x89, 0x50, 0x00, 0x01}, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("sub", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("sub", "nested.txt"), []byte("nested\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Standard slice
	res, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"README.md","offset":1,"limit":1}`})
	if err != nil || !strings.Contains(res, "# Hoshi") || strings.Contains(res, "second line") || !strings.Contains(res, "offset=2") {
		t.Fatalf("unexpected read result=%q err=%v", res, err)
	}
	// A directory is listed instead of failing; the model often calls read on one.
	for _, dir := range []string{"sub", "."} {
		args, _ := json.Marshal(map[string]string{"path": dir})
		got, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: string(args)})
		if err != nil || !strings.Contains(got, "read target is a directory") {
			t.Fatalf("read dir %q got=%q err=%v", dir, got, err)
		}
		if dir == "sub" && !strings.Contains(got, "nested.txt") {
			t.Fatalf("directory listing missing child: %q", got)
		}
	}
	// Accepts @path, ./path, in-workspace absolute path, and unknown fields
	absReadme := filepath.Join(root, "README.md")
	absArg, _ := json.Marshal(map[string]any{"path": absReadme, "offset": 2, "limit": 1, "extra_ignored": true})
	for _, args := range []string{
		`{"path":"@README.md","offset":2,"limit":1}`,
		`{"path":"./README.md","offset":2,"limit":1}`,
		string(absArg),
	} {
		got, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: args})
		if err != nil || !strings.Contains(got, "second line") {
			t.Fatalf("args=%s got=%q err=%v", args, got, err)
		}
	}
	// .env.example is allowed, .env is blocked
	if got, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":".env.example"}`}); err != nil || !strings.Contains(got, "EXAMPLE=1") {
		t.Fatalf("expected .env.example readable, got=%q err=%v", got, err)
	}
	for _, bad := range []string{`{"path":"../outside.txt"}`, `{"path":".env"}`, `{"path":"binary.dat"}`} {
		if _, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: bad}); err == nil {
			t.Fatalf("expected error for args=%s", bad)
		}
	}
}

func TestReadToolStreamsLargeFileWithoutRejecting(t *testing.T) {
	chdirTempWorkspace(t)
	var b strings.Builder
	// > 2 MiB file
	line := strings.Repeat("a", 1023) + "\n"
	for i := 0; i < 2200; i++ {
		b.WriteString(line)
	}
	if err := os.WriteFile("large.log", []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"large.log","offset":1,"limit":5}`})
	if err != nil {
		t.Fatalf("large file read failed: %v", err)
	}
	if !strings.Contains(got, "lines 1-5") || !strings.Contains(got, "offset=6") {
		t.Fatalf("unexpected large read output: %q", got[:min(len(got), 200)])
	}
}

func TestWorkspaceToolsRejectSymlinkEscape(t *testing.T) {
	chdirTempWorkspace(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("private_token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), "link.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"link.txt"}`}); err == nil {
		t.Fatal("read followed symlink outside workspace")
	}
	lsOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "ls", Arguments: `{}`})
	if err != nil || strings.Contains(lsOut, "link.txt") {
		t.Fatalf("ls leaked escaping symlink: out=%q err=%v", lsOut, err)
	}
	findOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "find", Arguments: `{"pattern":"*.txt"}`})
	if err != nil || strings.Contains(findOut, "link.txt") {
		t.Fatalf("find leaked escaping symlink: out=%q err=%v", findOut, err)
	}
	grepOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "grep", Arguments: `{"pattern":"private_token"}`})
	if err != nil || strings.Contains(grepOut, "private_token") {
		t.Fatalf("grep searched escaping symlink: out=%q err=%v", grepOut, err)
	}
}

func TestLsFindGrepRespectGitignoreAndLimits(t *testing.T) {
	chdirTempWorkspace(t)
	mustWrite := func(rel, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(rel), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rel, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(".gitignore", "build/\n*.log\n!keep.log\n")
	mustWrite(".git/config", "ignored git internals\n")
	mustWrite(".env", "API_KEY=secret\n")
	mustWrite("README.md", "Hello Hoshi\n")
	mustWrite("cmd/main.go", "package main\nfunc Hello() { /* target */ }\n")
	mustWrite("internal/sub/util.go", "package sub\nconst longLine = \""+strings.Repeat("x", 400)+"\"\n")
	mustWrite("build/out.go", "package build\nfunc Hello() {}\n")
	mustWrite("debug.log", "Hello from ignored log\n")
	mustWrite("keep.log", "Hello from kept log\n")

	// ls hides .git and .env, marks directories with /
	lsOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "ls", Arguments: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lsOut, "cmd/\n") || !strings.Contains(lsOut, "README.md\n") {
		t.Fatalf("ls missing expected entries:\n%s", lsOut)
	}
	if strings.Contains(lsOut, ".git/") || strings.Contains(lsOut, ".env\n") {
		t.Fatalf("ls exposed denied entries:\n%s", lsOut)
	}

	// find respects .gitignore and supports ** and basename patterns
	findGo, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "find", Arguments: `{"pattern":"*.go"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(findGo, "cmd/main.go") || !strings.Contains(findGo, "internal/sub/util.go") {
		t.Fatalf("find missed go files:\n%s", findGo)
	}
	if strings.Contains(findGo, "build/out.go") {
		t.Fatalf("find included gitignored build/:\n%s", findGo)
	}
	findLog, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "find", Arguments: `{"pattern":"*.log"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(findLog, "keep.log") || strings.Contains(findLog, "debug.log") {
		t.Fatalf("find did not handle negated gitignore properly:\n%s", findLog)
	}

	// grep respects .gitignore, glob filter, case-insensitivity (camelCase & snake_case), and line truncation
	grepOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "grep", Arguments: `{"pattern":"hello","ignoreCase":true,"glob":"*.go"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(grepOut, "cmd/main.go:2:") || strings.Contains(grepOut, "build/out.go") || strings.Contains(grepOut, "README.md") {
		t.Fatalf("unexpected grep output:\n%s", grepOut)
	}
	// Minified/long line truncation
	longOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "grep", Arguments: `{"pattern":"longLine"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(longOut, "…") {
		t.Fatalf("expected long grep line to be truncated:\n%s", longOut)
	}
	// Never leaks .env secrets
	secretOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "grep", Arguments: `{"pattern":"API_KEY"}`})
	if err != nil || strings.Contains(secretOut, "API_KEY") {
		t.Fatalf("grep leaked .env secret:\n%s err=%v", secretOut, err)
	}
}

func TestFormatToolCallSummary(t *testing.T) {
	cases := []struct {
		call chat.ToolCall
		want string
	}{
		{chat.ToolCall{Name: "ls", Arguments: `{}`}, "ls ."},
		{chat.ToolCall{Name: "ls", Arguments: `{"path":"internal"}`}, "ls internal"},
		{chat.ToolCall{Name: "find", Arguments: `{"pattern":"*.go","path":"cmd"}`}, "find *.go in cmd"},
		{chat.ToolCall{Name: "grep", Arguments: `{"pattern":"SupportsTools","path":"internal","glob":"*.go"}`}, `grep "SupportsTools" internal (*.go)`},
		{chat.ToolCall{Name: "read", Arguments: `{"path":"README.md","offset":10,"limit":20}`}, "read README.md:10-29"},
		{chat.ToolCall{Name: "semantic_search", Arguments: `{"query":"vim session"}`}, `XERJ "vim session"`},
	}
	for _, tc := range cases {
		if got := formatToolCallSummary(tc.call); got != tc.want {
			t.Errorf("formatToolCallSummary(%+v) = %q, want %q", tc.call, got, tc.want)
		}
	}
}

type toolCapableTestBackend struct {
	requests []chat.Request
}

func (b *toolCapableTestBackend) SupportsTools() bool { return true }

func (b *toolCapableTestBackend) Send(_ context.Context, req chat.Request, _ func(string)) chat.Result {
	b.requests = append(b.requests, req)
	return chat.Result{Text: "ok", StopReason: "end_turn"}
}

func TestHarnessControlsAdvertisedAndExecutableTools(t *testing.T) {
	backend := &toolCapableTestBackend{}
	h := store.Store{}
	a := &app{cfg: store.Settings{Provider: "bedrock", Tools: true}, session: h.New("harness", "m1"), backend: backend, out: io.Discard}
	for _, tc := range []struct {
		mode  string
		count int
	}{{store.HarnessChat, 0}, {store.HarnessReadOnly, 4}, {store.HarnessFull, 7}} {
		a.cfg.Harness = tc.mode
		a.dispatch([]terminal.Part{{Text: "hello"}})
		got := backend.requests[len(backend.requests)-1]
		if len(got.Tools) != tc.count {
			t.Fatalf("%s: got %d tools, want %d", tc.mode, len(got.Tools), tc.count)
		}
		if tc.mode != store.HarnessFull {
			if _, err := a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "shell", Arguments: `{"command":"echo bad"}`}); err == nil {
				t.Fatalf("%s allowed shell", tc.mode)
			}
		}
	}
}

func TestChatOnlyControlsToolDefinitions(t *testing.T) {
	backend := &toolCapableTestBackend{}
	var out bytes.Buffer
	a := &app{
		cfg: store.Settings{
			Provider:  "bedrock",
			MaxInput:  100000,
			MaxOutput: 1024,
			Tools:     true,
		},
		session: store.Session{ID: "s1", Model: "m1"},
		backend: backend,
		out:     &out,
		lang:    "en",
	}

	a.dispatch([]terminal.Part{{Text: "Explain this repo"}})
	if len(backend.requests) != 1 || len(backend.requests[0].Tools) != 4 || backend.requests[0].ToolChoice != "" {
		t.Fatalf("expected 4 tools with default auto choice, got %+v", backend.requests)
	}
	if !strings.Contains(backend.requests[0].System, "Tools: ls, find, grep, read.") {
		t.Fatalf("missing workspace system prompt: %q", backend.requests[0].System)
	}

	a.command("/style chat-only")
	a.dispatch([]terminal.Part{{Text: "Just chatting"}})
	if len(backend.requests) != 2 || len(backend.requests[1].Tools) != 0 || !strings.Contains(backend.requests[1].System, "Do not attempt to call tools") {
		t.Fatalf("expected zero tools and a chat-only instruction, got tools=%d system=%q", len(backend.requests[1].Tools), backend.requests[1].System)
	}

	a.command("/style normal")
	a.dispatch([]terminal.Part{{Text: "Check again"}})
	if len(backend.requests) != 3 || len(backend.requests[2].Tools) != 4 {
		t.Fatalf("expected 4 tools after /style normal, got %d", len(backend.requests[2].Tools))
	}
}

func TestExitAliasesAndSlashCompletionAndGitHeadReader(t *testing.T) {
	a := &app{lang: "en"}
	for _, cmd := range []string{"/exit", "/quit", "/q"} {
		if a.command(cmd) {
			t.Fatalf("%s should exit immediately without confirmation", cmd)
		}
	}
	for query, want := range map[string][]string{
		"/to": {"/tokens", "/history", "/editor"}, "/too": nil, "/ssn": {"/session"},
		"/tools o": nil, "/style chat": {"/style chat-only"},
	} {
		var got []string
		for _, item := range a.commandSuggestions(query) {
			got = append(got, strings.TrimSpace(item.Value))
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("suggestions for %q = %v, want %v", query, got, want)
		}
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/feature/fast\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if got := gitBranchFromDir(sub); got != "feature/fast" {
		t.Fatalf("gitBranchFromDir = %q, want %q", got, "feature/fast")
	}
}

func writeTestPNG(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInlineImagePathsLeadingTrailingQuotedAndOutOfWorkspaceRead(t *testing.T) {
	chdirTempWorkspace(t)
	outside := t.TempDir()
	imgPath := filepath.Join(outside, "ksp-clip-1796816189916-30579.png")
	spaceImg := filepath.Join(outside, "my shot.png")
	writeTestPNG(t, imgPath)
	writeTestPNG(t, spaceImg)

	// Slash command vs path disambiguation
	if isSlashCommand(imgPath + " 帮我解释这个图。") {
		t.Fatalf("treated image path %q as slash command", imgPath)
	}
	if !isSlashCommand("/help") || !isSlashCommand("/q") || !isSlashCommand("/unknown") {
		t.Fatal("normal slash commands must still be recognized")
	}

	backend := &toolCapableTestBackend{}
	var out bytes.Buffer
	a := &app{
		cfg: store.Settings{
			Provider:  "openai",
			MaxInput:  100000,
			MaxOutput: 1024,
			MaxEdge:   1568,
			MaxBytes:  1500000,
			Tools:     true,
		},
		session: store.Session{ID: "s1", Model: "vision-model"},
		backend: backend,
		out:     &out,
		lang:    "zh",
	}

	// 1) Leading absolute path (previously rejected as invalid slash command)
	a.dispatch([]terminal.Part{{Text: imgPath + " 帮我解释这个图。"}})
	if len(backend.requests) != 1 || len(backend.requests[0].Images) != 1 {
		t.Fatalf("leading image path not attached: requests=%d images=%d out=%q", len(backend.requests), len(backend.requests[0].Images), out.String())
	}
	if !strings.Contains(backend.requests[0].Text, "[attached image:") || !strings.Contains(backend.requests[0].Text, "帮我解释这个图。") {
		t.Fatalf("unexpected rewritten text: %q", backend.requests[0].Text)
	}

	// 2) Trailing path glued directly after CJK period (no whitespace)
	a.dispatch([]terminal.Part{{Text: "帮我解释这个图。" + imgPath}})
	if len(backend.requests) != 2 || len(backend.requests[1].Images) != 1 {
		t.Fatalf("trailing CJK-glued image path not attached: %+v", backend.requests)
	}

	// 3) Quoted path with space & file:// URI
	a.dispatch([]terminal.Part{{Text: "'" + spaceImg + "' 对比 file://" + imgPath}})
	if len(backend.requests) != 3 || len(backend.requests[2].Images) != 2 {
		t.Fatalf("expected 2 attached images for quoted+file:// paths, got %d", len(backend.requests[2].Images))
	}

	// 4) Nonexistent path & HTTP URL stay untouched as plain text
	a.dispatch([]terminal.Part{{Text: "看看 https://example.com/a.png 和 /tmp/does-not-exist-hoshi-999.png"}})
	if len(backend.requests) != 4 || len(backend.requests[3].Images) != 0 {
		t.Fatalf("unexpectedly attached nonexistent or HTTP image: %d", len(backend.requests[3].Images))
	}

	// 5) read tool itself can read PNG/JPEG outside workspace and return chat.Image
	argJSON, _ := json.Marshal(map[string]any{"path": imgPath})
	res, err := a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: string(argJSON)})
	if err != nil || len(res.Images) != 1 || res.Images[0].Format != "png" {
		t.Fatalf("read tool failed on out-of-workspace image: res=%+v err=%v", res, err)
	}
}

func TestCompactContextAndTailPreviewAndToolResultLine(t *testing.T) {
	backend := &toolCapableTestBackend{}
	var out bytes.Buffer
	a := &app{
		cfg:     store.Settings{Provider: "openai", MaxInput: 100000, MaxOutput: 1024, Tools: true},
		session: store.Session{ID: "0123456789abcdef0123456789abcdef", Name: "test", Model: "m1"},
		backend: backend,
		out:     &out,
		lang:    "en",
	}
	a.session.Turns = []store.Turn{
		{User: "q1", Assistant: "a1", Status: "complete"},
		{User: "q2", Assistant: "a2", Status: "complete"},
	}
	a.command("/compact")
	if len(backend.requests) != 1 || len(backend.requests[0].History) != 2 || len(backend.requests[0].Tools) != 0 {
		t.Fatalf("unexpected compact request: %+v", backend.requests)
	}
	if a.session.ContextStart != 2 || len(a.session.Turns) != 3 || a.session.Turns[2].Assistant != "ok" {
		t.Fatalf("compact did not advance ContextStart: start=%d turns=%+v", a.session.ContextStart, a.session.Turns)
	}

	// Tail preview keeps open fenced code blocks balanced
	big := "intro\n```go\n" + strings.Repeat("fmt.Println(1)\n", 400)
	tail := tailPreviewText(big, 80, 20)
	if len(tail) >= len(big) || !strings.HasPrefix(tail, "```\n") {
		t.Fatalf("expected fenced tail preview, len=%d/%d prefix=%q", len(tail), len(big), tail[:min(len(tail), 20)])
	}

	// Tool result formatting
	line := formatToolResultLine(chat.ToolCall{Name: "read", Arguments: `{"path":"README.md"}`}, 3_000_000, chat.ToolOutput{Text: "a\nb\n"}, nil)
	if line != "✓ read README.md · 3ms · 2L" {
		t.Fatalf("formatToolResultLine = %q", line)
	}
	styled := formatToolResultStyled(chat.ToolCall{Name: "read", Arguments: `{"path":"README.md"}`}, 3_000_000, chat.ToolOutput{Text: "a\nb\n"}, nil, true)
	if !strings.Contains(styled, "\x1b[32m✓\x1b[0m") || !strings.Contains(styled, "\x1b[36mread\x1b[0m") {
		t.Fatalf("unexpected styled tool line: %q", styled)
	}
	xerjLine := formatToolResultStyled(chat.ToolCall{Name: "semantic_search", Arguments: `{"query":"vim"}`}, 3_000_000, chat.ToolOutput{Text: "a\n"}, nil, true)
	if !strings.Contains(xerjLine, "\x1b[35m✶\x1b[0m") || !strings.Contains(xerjLine, "\x1b[35mXERJ\x1b[0m") {
		t.Fatalf("unexpected XERJ tool line: %q", xerjLine)
	}
}

func TestDiscoverProjectContextHotkeysAndWelcomeBanner(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Repo Guide\nUse pure Go.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "cmd", "app")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	label, content := discoverProjectContextFrom(sub)
	if label != "../../AGENTS.md" || !strings.Contains(content, "Use pure Go.") {
		t.Fatalf("discoverProjectContextFrom = (%q, %q)", label, content)
	}

	var out bytes.Buffer
	a := &app{
		cfg:     store.Settings{Provider: "openai", Thinking: chat.ThinkingOff, Tools: true},
		session: store.Session{ID: "s1", Model: "qwen4"},
		out:     &out,
		lang:    "zh",
	}
	a.showWelcome()
	banner := out.String()
	if !strings.HasPrefix(banner, "✦ hoshi") || strings.Count(banner, "\n") != 1 {
		t.Fatalf("expected single-line header with title and workspace, got %q", banner)
	}
	if _, ok := a.handleHotkey(15); ok || !a.cfg.Tools {
		t.Fatalf("Ctrl+O should leave tools unchanged, tools=%t", a.cfg.Tools)
	}
	if _, ok := a.handleHotkey(20); !ok || a.cfg.Thinking != chat.ThinkingOn {
		t.Fatalf("Ctrl+T should cycle thinking off->on, got %q", a.cfg.Thinking)
	}
	if _, ok := a.handleHotkey(20); !ok || a.cfg.Thinking != chat.ThinkingAuto {
		t.Fatalf("Ctrl+T should cycle thinking on->auto, got %q", a.cfg.Thinking)
	}

	// /help prints aligned commands directly without triggering menu recursion
	out.Reset()
	if !a.command("/help") {
		t.Fatal("/help should keep session running")
	}
	helpOut := out.String()
	if !strings.Contains(helpOut, "/model") || strings.Contains(helpOut, "/tools") || !strings.Contains(helpOut, "/index") || !strings.Contains(helpOut, "/update") || strings.Contains(helpOut, "Ctrl+O") || !strings.Contains(helpOut, "Ctrl+W") {
		t.Fatalf("unexpected /help output: %q", helpOut)
	}
	out.Reset()
	a.command("/mod")
	if !strings.Contains(out.String(), "/model") {
		t.Fatalf("expected /model suggestion for /mod, got %q", out.String())
	}
}

func TestStylesKeepFullHistoryAndTools(t *testing.T) {
	chdirTempWorkspace(t)
	if err := os.WriteFile("AGENTS.md", []byte("Secret project guide marker\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	for i := 0; i < 120; i++ {
		lines.WriteString("line content\n")
	}
	if err := os.WriteFile("sample.txt", []byte(lines.String()), 0600); err != nil {
		t.Fatal(err)
	}

	backend := &toolCapableTestBackend{}
	var out bytes.Buffer
	a := &app{
		cfg: store.Settings{
			Provider:  "openai",
			MaxInput:  64,
			MaxOutput: 16,
			MaxEdge:   1568,
			MaxBytes:  1500000,
			Tools:     true,
			Style:     "normal",
		},
		session: store.Session{ID: "0123456789abcdef0123456789abcdef", Name: "s", Model: "qwen3:4b"},
		backend: backend,
		out:     &out,
		lang:    "zh",
	}
	for i := 0; i < 6; i++ {
		a.session.Turns = append(a.session.Turns, store.Turn{User: "q", Assistant: "a", Status: "complete"})
	}

	// Normal mode keeps all 6 turns, loads AGENTS.md, no style suffix
	a.dispatch([]terminal.Part{{Text: "hello"}})
	req0 := backend.requests[0]
	if len(req0.History) != 6 || !strings.Contains(req0.System, "Secret project guide marker") || strings.Contains(req0.System, "Reply concisely") {
		t.Fatalf("normal mode unexpected: history=%d system=%q", len(req0.History), req0.System)
	}

	// /style brief injects concise instruction without setting an output limit.
	a.command("/style brief")
	a.dispatch([]terminal.Part{{Text: "what is a mutex?"}})
	req1 := backend.requests[1]
	if !strings.Contains(req1.System, "Reply concisely") || req1.MaxOutput != 0 {
		t.Fatalf("brief mode unexpected: maxOut=%d system=%q", req1.MaxOutput, req1.System)
	}

	// /style detailed injects detailed instruction
	a.command("/style detailed")
	a.dispatch([]terminal.Part{{Text: "explain mutex"}})
	req2 := backend.requests[2]
	if !strings.Contains(req2.System, "Reply thoroughly") {
		t.Fatalf("detailed mode missing prompt: %q", req2.System)
	}

	// Brief style keeps full history and tool access while requesting concise answers.
	a.command("/style brief")
	a.dispatch([]terminal.Part{{Text: "check sample.txt"}})
	req3 := backend.requests[3]
	if len(req3.History) != 9 || req3.MaxOutput != 0 || len(req3.Tools) != 4 {
		t.Fatalf("brief request: history=%d maxOut=%d tools=%d", len(req3.History), req3.MaxOutput, len(req3.Tools))
	}
	if !strings.Contains(req3.System, "Secret project guide marker") || !strings.Contains(req3.System, "Reply concisely") {
		t.Fatalf("brief mode system prompt unexpected: %q", req3.System)
	}
	if a.imageMaxEdge() != 1568 || a.imageMaxBytes() != 1500000 {
		t.Fatalf("brief style changed image dimensions or size: edge=%d bytes=%d", a.imageMaxEdge(), a.imageMaxBytes())
	}
	readOut, err := a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"sample.txt"}`})
	if err != nil || !strings.Contains(readOut.Text, "lines 1-120 of 120") {
		t.Fatalf("brief style read tool failed, got err=%v text=%q", err, readOut.Text[:min(len(readOut.Text), 120)])
	}
}

func TestReadToolsAllowOutsideAccessWhenEnabled(t *testing.T) {
	chdirTempWorkspace(t)
	outside := t.TempDir()
	target := filepath.Join(outside, "pi.go")
	if err := os.WriteFile(target, []byte("package pi\nfunc SearchAgent() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	limits := normalToolLimits
	limits.allowOutside = true
	call := func(name, args string) (string, error) {
		return workspaceToolHandlerWithLimits(context.Background(), chat.ToolCall{Name: name, Arguments: args}, limits)
	}
	readArgs, _ := json.Marshal(map[string]string{"path": target})
	if got, err := call("read", string(readArgs)); err != nil || !strings.Contains(got, "SearchAgent") {
		t.Fatalf("outside read failed: %q %v", got, err)
	}
	lsArgs, _ := json.Marshal(map[string]string{"path": outside})
	if got, err := call("ls", string(lsArgs)); err != nil || !strings.Contains(got, "pi.go") {
		t.Fatalf("outside ls failed: %q %v", got, err)
	}
	findArgs, _ := json.Marshal(map[string]string{"pattern": "*.go", "path": outside})
	if got, err := call("find", string(findArgs)); err != nil || !strings.Contains(got, "pi.go") {
		t.Fatalf("outside find failed: %q %v", got, err)
	}
	grepArgs, _ := json.Marshal(map[string]string{"pattern": "SearchAgent", "path": outside})
	if got, err := call("grep", string(grepArgs)); err != nil || !strings.Contains(got, "SearchAgent") {
		t.Fatalf("outside grep failed: %q %v", got, err)
	}

	limits.allowOutside = false
	if _, err := call("read", string(readArgs)); err == nil {
		t.Fatal("read outside should fail when read_outside is disabled")
	}

	secretDir := filepath.Join(outside, ".aws")
	if err := os.Mkdir(secretDir, 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(secretDir, "credentials")
	if err := os.WriteFile(secret, []byte("secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	limits.allowOutside = true
	secretArgs, _ := json.Marshal(map[string]string{"path": secret})
	if _, err := call("read", string(secretArgs)); err == nil {
		t.Fatal("denied credential directory was readable")
	}

	a := &app{cfg: store.Settings{ReadOutside: true}}
	if got, err := a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: string(readArgs)}); err != nil || !strings.Contains(got.Text, "SearchAgent") {
		t.Fatalf("app outside read failed: %q %v", got.Text, err)
	}
}

func TestChatOnlyStylePausesToolsAndPersists(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg, err := store.Load(store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools = true
	cfg.System = "Custom system instructions."
	cfg.Index.Enabled = true
	cfg.Search.Enabled = true
	backend := &toolCapableTestBackend{}
	var out bytes.Buffer
	a := app{cfg: cfg, backend: backend, out: &out, lang: "en",
		prefs: store.Store{Root: cfg.StateDir, Enabled: true}, session: store.Store{}.New("fixture", "test.model")}
	a.cfg.Thinking = chat.ThinkingOn
	a.command("/style chat only")
	if a.cfg.Thinking != chat.ThinkingOff {
		t.Fatalf("chat-only should disable thinking, got %q", a.cfg.Thinking)
	}
	if status, handled := a.handleHotkey(15); handled || status != "" || !a.cfg.Tools {
		t.Fatalf("unexpected tools shortcut in Chat Only: %q, handled=%t, tools=%t", status, handled, a.cfg.Tools)
	}
	a.dispatch([]terminal.Part{{Text: "Read README.md"}})
	req := backend.requests[0]
	if req.Thinking != chat.ThinkingOff || len(req.Tools) != 0 || req.ToolHandler != nil || req.ToolRichHandler != nil || req.OnToolCall != nil ||
		!strings.Contains(req.System, "Do not attempt to call tools") || !strings.Contains(req.System, cfg.System) || strings.Contains(req.System, "Top-level entries:") {
		t.Fatalf("unexpected chat-only request: %+v", req)
	}
	restarted, err := store.Load(store.Options{})
	if err != nil || restarted.Style != store.StyleChatOnly || !restarted.Tools {
		t.Fatalf("unexpected persisted settings: %s, tools=%t, %v", restarted.Style, restarted.Tools, err)
	}
	a.command("/style normal")
	a.dispatch([]terminal.Part{{Text: "hello"}})
	if req = backend.requests[1]; len(req.Tools) != 5 || strings.Contains(req.System, "Do not attempt to call tools") || requestHasTool(req, "semantic_search") {
		t.Fatalf("tools did not resume: %+v", req)
	}
}
