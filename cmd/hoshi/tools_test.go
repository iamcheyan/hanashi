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
	"runtime"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
	"golang.org/x/image/bmp"
	"golang.org/x/text/unicode/norm"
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

func TestResolveToolPathUsesPiPathNormalization(t *testing.T) {
	root := chdirTempWorkspace(t)
	if err := os.WriteFile("report file.txt", []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"@report file.txt", "report\u00a0file.txt", "file://" + filepath.ToSlash(filepath.Join(root, "report file.txt"))} {
		resolved, _, err := resolveToolPath(root, path, false, false)
		if err != nil || resolved != filepath.Join(root, "report file.txt") {
			t.Errorf("resolveToolPath(%q) = %q, %v", path, resolved, err)
		}
	}
}

func TestResolveToolPathUsesPiMacOSFilenameFallbacks(t *testing.T) {
	root := chdirTempWorkspace(t)
	decomposedName := norm.NFD.String("café.txt")
	if err := os.WriteFile(decomposedName, []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	resolved, _, err := resolveToolPath(root, "café.txt", false, false)
	if err != nil || resolved != filepath.Join(root, decomposedName) {
		t.Fatalf("NFC path fallback = %q, %v", resolved, err)
	}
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
	// Pi's read tool requires a file path. Directory discovery belongs to ls/find.
	for _, dir := range []string{"sub", "."} {
		args, _ := json.Marshal(map[string]string{"path": dir})
		if _, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: string(args)}); err == nil {
			t.Fatalf("read should reject directory path %q", dir)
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
	// Pi-compatible read exposes ordinary dotfiles.
	if got, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":".env"}`}); err != nil || !strings.Contains(got, "SECRET=value") {
		t.Fatalf("expected .env readable, got=%q err=%v", got, err)
	}
	if got, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":".env.example"}`}); err != nil || !strings.Contains(got, "EXAMPLE=1") {
		t.Fatalf("expected .env.example readable, got=%q err=%v", got, err)
	}
	for _, bad := range []string{`{"path":"../outside.txt"}`, `{"path":"binary.dat"}`} {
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
	if !strings.Contains(got, "2196 more lines in file") || !strings.Contains(got, "offset=6") {
		t.Fatalf("unexpected large read output: %q", got[:min(len(got), 200)])
	}
}

func TestReadPreservesTrailingBlankLineInSelectedRange(t *testing.T) {
	chdirTempWorkspace(t)
	selected := strings.Repeat("row\n", readDefaultLimit)
	if err := os.WriteFile("selection.txt", []byte(selected+"\nnext"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := workspaceToolHandler(context.Background(), chat.ToolCall{
		Name: "read", Arguments: `{"path":"selection.txt","limit":2001}`,
	})
	want := selected + "\n\n[1 more lines in file. Use offset=2002 to continue.]"
	if got != want || err != nil {
		t.Fatalf("unexpected selection ending: %q, %v", got[max(0, len(got)-100):], err)
	}
}

func TestReadDetectsImageContentsIndependentlyOfExtension(t *testing.T) {
	chdirTempWorkspace(t)
	writeTestPNG(t, "image.txt")
	if err := os.WriteFile("notes.png", []byte("plain text"), 0600); err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: store.Settings{Harness: store.HarnessReadOnly, Tools: true}}
	got, err := a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"image.txt"}`})
	if err != nil || len(got.Images) != 1 || got.Images[0].Format != "png" {
		t.Fatalf("image detection failed: %q, %v", got.Text, err)
	}
	got, err = a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"notes.png"}`})
	if err != nil || len(got.Images) != 0 || got.Text != "plain text" {
		t.Fatalf("text detection failed: %q, %v", got.Text, err)
	}
}

func TestReadImageToolReportsResizeAndConversion(t *testing.T) {
	chdirTempWorkspace(t)
	img := image.NewRGBA(image.Rect(0, 0, 120, 60))
	file, err := os.Create("image.bmp")
	if err != nil {
		t.Fatal(err)
	}
	if err := bmp.Encode(file, img); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: store.Settings{Harness: store.HarnessReadOnly, Tools: true, MaxEdge: 60}}
	read := func(path string) chat.ToolOutput {
		t.Helper()
		result, err := a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":` + string(mustJSON(t, path)) + "}"})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := read("image.bmp")
	want := "Read image file [image/png]\n[Image converted from image/bmp to image/png.]\n[Image: original 120x60, displayed at 60x30. Multiply coordinates by 2.00 to map to original image.]"
	if result.Text != want || len(result.Images) != 1 || result.Images[0].Width != 60 {
		t.Fatalf("unexpected resized image result: %q", result.Text)
	}
	autoResize := false
	a.cfg.PiRun.Images.AutoResize = &autoResize
	result = read("image.bmp")
	if result.Text != strings.Split(want, "\n[Image: ")[0] || len(result.Images) != 1 || result.Images[0].Width != 120 {
		t.Fatalf("unexpected unscaled image result: %q", result.Text)
	}
	a.cfg.MaxBytes = 10
	result = read("image.bmp")
	if len(result.Images) != 0 || !strings.Contains(result.Text, "automatic resizing is disabled") {
		t.Fatalf("disabled auto-resize bypassed Hoshi's hard byte cap: %q", result.Text)
	}
	a.cfg.MaxBytes = 0
	autoResize = true
	if err := os.WriteFile("broken.png", []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result = read("broken.png")
	if result.Text != "Read image file [image/png]\n[Image omitted: could not be resized below the inline image size limit.]" || len(result.Images) != 0 {
		t.Fatalf("unexpected failed image result: %q", result.Text)
	}
}

func TestImageResizeOptionsApplyPiModelProfileWithinHoshiEdgeCap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(`{"providers":{"openai":{"models":[{"id":"vision","inputLimits":{"images":{"resize":{"maxWidth":9000,"maxHeight":1400,"maxBytes":900000,"jpegQuality":72}}}}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: store.Settings{Provider: "openai", MaxEdge: 1600}, session: store.Session{Model: "vision"}}
	got := a.imageResizeOptions()
	if got.MaxWidth != 1600 || got.MaxHeight != 1400 || got.MaxBase64Bytes != 900000 || got.JPEGQuality != 72 || got.MaxBytes != a.imageMaxBytes() {
		profile, ok := store.LoadPiImageResizeProfile("openai", "vision")
		t.Fatalf("profile was not applied within Hoshi caps: %+v; profile=%+v ok=%v dir=%q", got, profile, ok, os.Getenv("PI_CODING_AGENT_DIR"))
	}
}

func TestReadToolPreservesImageForTextOnlyModelHistory(t *testing.T) {
	chdirTempWorkspace(t)
	writeTestPNG(t, "image.png")
	vision := false
	a := &app{
		cfg: store.Settings{
			Harness: store.HarnessReadOnly,
			Tools:   true,
			Models:  map[string]store.ModelInfo{"text-model": {ID: "text-model", Vision: &vision}},
		},
		session: store.Session{Model: "text-model"},
	}
	result, err := a.workspaceRichToolHandler(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"image.png"}`})
	if err != nil || len(result.Images) != 1 || !strings.Contains(string(result.Details), `"imageUnsupportedByModel":"text-model"`) {
		t.Fatalf("image result was not retained for session replay: %+v err=%v", result, err)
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
	mustWrite("internal/sub/util.go", "package sub\nconst longLine = \""+strings.Repeat("x", 600)+"\"\n")
	mustWrite("build/out.go", "package build\nfunc Hello() {}\n")
	mustWrite("debug.log", "Hello from ignored log\n")
	mustWrite("keep.log", "Hello from kept log\n")

	// ls includes dotfiles and marks directories with /.
	lsOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "ls", Arguments: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lsOut, "cmd/") || !strings.Contains(lsOut, "README.md") {
		t.Fatalf("ls missing expected entries:\n%s", lsOut)
	}
	if !strings.Contains(lsOut, ".git/") || !strings.Contains(lsOut, ".env\n") {
		t.Fatalf("ls omitted dotfiles:\n%s", lsOut)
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
	findPath, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "find", Arguments: "{\"pattern\":\"cmd/*.go\"}"})
	if err != nil || !strings.Contains(findPath, "cmd/main.go") {
		t.Fatalf("find path glob did not match relative to search root: %q err=%v", findPath, err)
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
	if err := os.WriteFile("context.txt", []byte("before\nmatch\nafter\n"), 0600); err != nil {
		t.Fatal(err)
	}
	contextOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "grep", Arguments: "{\"pattern\":\"match\",\"path\":\"context.txt\",\"context\":1}"})
	if err != nil || !strings.Contains(contextOut, "context.txt-1- before") || !strings.Contains(contextOut, "context.txt-3- after") {
		t.Fatalf("grep context was not included: %q err=%v", contextOut, err)
	}
	// Minified/long line truncation
	longOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "grep", Arguments: `{"pattern":"longLine"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(longOut, "... [truncated]") {
		t.Fatalf("expected long grep line to be truncated:\n%s", longOut)
	}
	// Pi-compatible grep searches dotfiles.
	secretOut, err := workspaceToolHandler(context.Background(), chat.ToolCall{Name: "grep", Arguments: `{"pattern":"API_KEY"}`})
	if err != nil || !strings.Contains(secretOut, ".env:1:") {
		t.Fatalf("grep omitted dotfile match:\n%s err=%v", secretOut, err)
	}
}

func TestFindGlobUsesSmartCaseAndTrailingRecursiveGlob(t *testing.T) {
	for _, tc := range []struct {
		pattern, candidate string
		want               bool
	}{
		{"src/*.go", "SRC/Main.GO", true},
		{"Src/*.go", "src/Main.go", false},
		{"src/**", "src/nested/file.go", true},
		{"src/**", "src", false},
	} {
		match, err := compileFindGlob(tc.pattern)
		if err != nil {
			t.Fatalf("compileFindGlob(%q): %v", tc.pattern, err)
		}
		if got := match(tc.candidate); got != tc.want {
			t.Errorf("pattern %q match %q = %v, want %v", tc.pattern, tc.candidate, got, tc.want)
		}
	}
}

func TestFindWithoutFDIncludesMatchingDirectories(t *testing.T) {
	chdirTempWorkspace(t)
	t.Setenv("PATH", t.TempDir())
	for _, dir := range []string{"src/Empty", "src/Nested", "other/src", ".git/src"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	got, err := runFindTool(context.Background(), `{"pattern":"./src/{empty,nested}"}`, normalToolLimits)
	if err != nil || got != "src/Empty/\nsrc/Nested/" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestGrepReportsExtraMatchAtContextBoundary(t *testing.T) {
	chdirTempWorkspace(t)
	filename := "context.txt"
	content := "before\nneedle\nneedle " + strings.Repeat("😀", 260) + "\nafter\n"
	if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	original := ripgrepPath
	t.Cleanup(func() { ripgrepPath = original })
	for _, rg := range []string{original(), ""} {
		ripgrepPath = func() string { return rg }
		got, err := runGrepTool(context.Background(), `{"pattern":"needle","path":"context.txt","context":1,"limit":1}`, normalToolLimits)
		want := "context.txt-1- before\ncontext.txt:2: needle\ncontext.txt-3- needle " + strings.Repeat("😀", 246) + "... [truncated]\n\n[1 matches limit reached. Use limit=2 for more, or refine pattern. Some lines truncated to 500 chars. Use read tool to see full lines]"
		if err != nil || got != want {
			t.Fatalf("rg=%q returned %q, %v", rg, got, err)
		}
	}
}

func TestGrepPiJSONHandlesColonPathsAndMatchLimitContext(t *testing.T) {
	if runtime.GOOS == "windows" || ripgrepPath() == "" {
		t.Skip("requires ripgrep and a filesystem supporting colons in file names")
	}
	chdirTempWorkspace(t)
	if err := os.MkdirAll("sub", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("sub/file:123.txt", []byte("before\nneedle\nafter\ngap\nsecond\nlast\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := workspaceToolHandler(context.Background(), chat.ToolCall{
		Name: "grep", Arguments: "{\"pattern\":\"needle|second\",\"path\":\"sub\",\"context\":1,\"limit\":1}",
	})
	if err != nil || !strings.Contains(got, "file:123.txt:2: needle") || !strings.Contains(got, "file:123.txt-1- before") || !strings.Contains(got, "file:123.txt-3- after") || !strings.Contains(got, "1 matches limit reached") {
		t.Fatalf("grep lost Pi JSON path/context/limit semantics: %q err=%v", got, err)
	}
}

func TestGrepFallbackKeepsMatchesInsideFinalContextWindow(t *testing.T) {
	chdirTempWorkspace(t)
	if err := os.WriteFile("context-limit.txt", []byte("needle\nmore needle\nafter\nlater needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	previous := ripgrepPath
	ripgrepPath = func() string { return "" }
	t.Cleanup(func() { ripgrepPath = previous })
	got, err := workspaceToolHandler(context.Background(), chat.ToolCall{
		Name: "grep", Arguments: "{\"pattern\":\"needle\",\"path\":\"context-limit.txt\",\"context\":2,\"limit\":1}",
	})
	if err != nil || !strings.Contains(got, "context-limit.txt:1: needle") || !strings.Contains(got, "context-limit.txt-2- more needle") || !strings.Contains(got, "context-limit.txt-3- after") || !strings.Contains(got, "1 matches limit reached") || strings.Contains(got, "later needle") {
		t.Fatalf("fallback did not preserve the final context window: %q err=%v", got, err)
	}
}

func TestGrepFallbackUsesUnicodePiShorthandClasses(t *testing.T) {
	for _, tc := range []struct{ pattern, text string }{
		{`^\d+$`, "٤٢"},
		{`^\w+$`, "café_٣"},
		{`^\s+$`, "　"},
		{`^\D+$`, "abc"},
		{`^\W+$`, "💠"},
		{`^\S+$`, "abc"},
	} {
		re, err := compilePiRegex(tc.pattern)
		if err != nil || !re.MatchString(tc.text) {
			t.Errorf("compilePiRegex(%q): re=%v err=%v should match %q", tc.pattern, re, err, tc.text)
		}
	}
	if _, err := compilePiRegex(`(?=lookahead)`); err == nil {
		t.Fatal("accepted a look-around unsupported by Pi's Rust regex engine")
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

func TestPiDefaultToolsDoNotUpgradeReadOnlyHarness(t *testing.T) {
	backend := &toolCapableTestBackend{}
	a := &app{
		cfg: store.Settings{
			Provider:          "bedrock",
			Tools:             true,
			Harness:           store.HarnessReadOnly,
			PiDefaultTools:    []string{"read", "bash", "edit", "write"},
			PiDefaultToolsSet: true,
		},
		session: store.Session{ID: "s1", Model: "m1"},
		backend: backend,
		out:     io.Discard,
	}
	a.dispatch([]terminal.Part{{Text: "read only"}})
	if len(backend.requests) != 1 || len(backend.requests[0].Tools) != 1 || backend.requests[0].Tools[0].Name != "read" {
		t.Fatalf("Pi defaultTools bypassed readonly tool selection: %+v", backend.requests)
	}
	// Only check the tool description section, not the project context
	// (AGENTS.md) which may naturally mention tool names.
	sysPrompt := backend.requests[0].System
	if idx := strings.Index(sysPrompt, "<project_context"); idx >= 0 {
		sysPrompt = sysPrompt[:idx]
	}
	if strings.Contains(sysPrompt, "ls or find") || strings.Contains(sysPrompt, "grep") {
		t.Fatalf("system prompt advertised disabled tools: %q", sysPrompt)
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
		"/tools o": nil, "/style chat": nil,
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
			Provider:    "openai",
			MaxInput:    100000,
			MaxOutput:   1024,
			MaxEdge:     1568,
			MaxBytes:    1500000,
			Tools:       true,
			ReadOutside: true,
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
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(sub, "AGENTS.override.md"), []byte("Subproject guide"), 0600); err != nil {
		t.Fatal(err)
	}
	files := discoverProjectContextFrom(sub)
	if len(files) < 2 || !strings.Contains(files[len(files)-2].text, "Use pure Go.") || files[len(files)-1].text != "Subproject guide" {
		t.Fatalf("project context = %+v", files)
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
	if err != nil || !strings.Contains(readOut.Text, "line content") || strings.Contains(readOut.Text, "File:") {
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
	if got, err := call("read", string(secretArgs)); err != nil || !strings.Contains(got, "secret") {
		t.Fatalf("Pi-compatible outside read failed: %q %v", got, err)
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
