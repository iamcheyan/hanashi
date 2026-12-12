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
	"unicode"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"golang.org/x/text/unicode/norm"
)

const (
	shellMaxBytes   = 50 * 1024
	shellMaxLines   = 2000
	shellMaxTimeout = 2147483.647
)

type editReplacement struct {
	start, end int
	text       string
	index      int
}

// fullTools are opt-in: callers must only advertise and dispatch these in full mode.
var fullTools = []chat.ToolDefinition{
	{Name: "write", Sequential: true, Description: "Create or overwrite a UTF-8 file, creating parent directories. Paths may be relative, absolute, or start with ~/.", Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "required": []string{"path", "content"},
	}},
	{Name: "edit", Sequential: true, Description: "Apply exact, unique, non-overlapping replacements against the original UTF-8 file. Batch disjoint edits in one call.", Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "edits": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "properties": map[string]any{"oldText": map[string]any{"type": "string", "minLength": 1}, "newText": map[string]any{"type": "string"}}, "required": []string{"oldText", "newText"}}}, "oldText": map[string]any{"type": "string"}, "newText": map[string]any{"type": "string"}}, "required": []string{"path"},
	}},
	{Name: "shell", Sequential: true, Description: "Execute a shell command in the current directory. Returns combined stdout/stderr, limited to the last 2000 lines or 50 KiB. Full truncated output is saved to a temporary file. Optional timeout in seconds; no default timeout.", Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}, "timeout": map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": shellMaxTimeout}}, "required": []string{"command"},
	}},
}

func fullToolHandler(ctx context.Context, call chat.ToolCall) (chat.ToolOutput, error) {
	return fullToolHandlerWithApproval(ctx, call, nil)
}

func fullToolHandlerWithApproval(ctx context.Context, call chat.ToolCall, approve func(context.Context, chat.ToolCall) error) (chat.ToolOutput, error) {
	return fullToolHandlerWithProgress(ctx, call, approve, nil)
}

func fullToolHandlerWithProgress(ctx context.Context, call chat.ToolCall, approve func(context.Context, chat.ToolCall) error, update func(chat.ToolOutput)) (chat.ToolOutput, error) {
	if approve != nil {
		if err := approve(ctx, call); err != nil {
			return chat.ToolOutput{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	switch call.Name {
	case "write":
		return runWriteTool(ctx, call.Arguments)
	case "edit":
		return runEditTool(ctx, call.Arguments)
	case "shell":
		text, err := runShellToolWithUpdates(ctx, call.Arguments, func(text string) {
			if update != nil {
				update(chat.ToolOutput{Text: text})
			}
		})
		return chat.ToolOutput{Text: text}, err
	default:
		return chat.ToolOutput{}, fmt.Errorf("unsupported full tool: %s", call.Name)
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

func runWriteTool(ctx context.Context, raw string) (chat.ToolOutput, error) {
	obj, err := fullToolObject(raw)
	if err != nil {
		return chat.ToolOutput{}, err
	}
	path, err := fullToolPath(obj)
	if err != nil {
		return chat.ToolOutput{}, err
	}
	content, err := fullToolString(obj, "content")
	if err != nil {
		return chat.ToolOutput{}, err
	}
	fullMutationMu.Lock()
	defer fullMutationMu.Unlock()
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	var before []byte
	existed, oversized := false, false
	if st, err := os.Stat(path); err == nil {
		if !st.Mode().IsRegular() {
			return chat.ToolOutput{}, errors.New("write requires a regular file")
		}
		existed = true
		oversized = st.Size() > 2<<20
		if !oversized {
			before, err = os.ReadFile(path)
			if err != nil {
				return chat.ToolOutput{}, err
			}
			oversized = len(before) > 2<<20
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return chat.ToolOutput{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return chat.ToolOutput{}, err
	}
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	if err := os.WriteFile(path, []byte(content), 0666); err != nil {
		return chat.ToolOutput{}, err
	}
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	displayPath, _ := fullToolString(obj, "path")
	preview := "(diff omitted: previous file exceeds 2 MiB)"
	if !oversized {
		preview = fileChangeDiff(string(before), content, existed)
	}
	return chat.ToolOutput{Text: "Successfully wrote to " + displayPath, Preview: preview}, nil
}

func runEditTool(ctx context.Context, raw string) (chat.ToolOutput, error) {
	obj, err := fullToolObject(raw)
	if err != nil {
		return chat.ToolOutput{}, err
	}
	path, err := fullToolPath(obj)
	if err != nil {
		return chat.ToolOutput{}, err
	}
	displayPath, _ := fullToolString(obj, "path")
	edits, err := parsePiEditArguments(obj)
	if err != nil || len(edits) == 0 {
		return chat.ToolOutput{}, errors.New("Edit tool input is invalid. edits must contain at least one replacement.")
	}
	fullMutationMu.Lock()
	defer fullMutationMu.Unlock()
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return chat.ToolOutput{}, fmt.Errorf("Could not edit file: %s. Error code: ENOENT.", displayPath)
	}
	if err != nil {
		return chat.ToolOutput{}, err
	}
	if !st.Mode().IsRegular() {
		return chat.ToolOutput{}, errors.New("edit requires a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return chat.ToolOutput{}, err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return chat.ToolOutput{}, errors.New("edit requires a UTF-8 text file")
	}
	content := string(data)
	bom := ""
	if strings.HasPrefix(content, "\uFEFF") {
		bom, content = "\uFEFF", content[len("\uFEFF"):]
	}
	normalized, offsets := normalizeEditContent(content)
	type pendingEdit struct {
		oldText string
		newText string
		index   int
	}
	pending := make([]pendingEdit, 0, len(edits))
	useFuzzyMatch := false
	for i, edit := range edits {
		if err := ctx.Err(); err != nil {
			return chat.ToolOutput{}, err
		}
		old, err := fullToolString(edit, "oldText")
		if err != nil {
			return chat.ToolOutput{}, err
		}
		text, err := fullToolString(edit, "newText")
		if err != nil {
			return chat.ToolOutput{}, err
		}
		if old == "" {
			if len(edits) == 1 {
				return chat.ToolOutput{}, fmt.Errorf("oldText must not be empty in %s.", displayPath)
			}
			return chat.ToolOutput{}, fmt.Errorf("edits[%d].oldText must not be empty in %s.", i, displayPath)
		}
		old = strings.ReplaceAll(strings.ReplaceAll(old, "\r\n", "\n"), "\r", "\n")
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		if !strings.Contains(normalized, old) {
			useFuzzyMatch = true
		}
		pending = append(pending, pendingEdit{oldText: old, newText: text, index: i})
	}
	fuzzyContent := normalizeEditForFuzzyMatch(normalized)
	replacementBase := normalized
	if useFuzzyMatch {
		replacementBase = fuzzyContent
	}
	replacements := make([]editReplacement, 0, len(pending))
	for _, edit := range pending {
		old := edit.oldText
		start := strings.Index(replacementBase, old)
		fuzzyOld := normalizeEditForFuzzyMatch(old)
		if start < 0 && useFuzzyMatch && fuzzyOld != "" {
			old = fuzzyOld
			start = strings.Index(replacementBase, old)
		}
		if start < 0 {
			if len(pending) == 1 {
				return chat.ToolOutput{}, fmt.Errorf("Could not find the exact text in %s. The old text must match exactly including all whitespace and newlines.", displayPath)
			}
			return chat.ToolOutput{}, fmt.Errorf("Could not find edits[%d] in %s. The oldText must match exactly including all whitespace and newlines.", edit.index, displayPath)
		}
		// Ambiguous targets are rejected even when the matches overlap.
		occurrences := countEditOccurrences(fuzzyContent, fuzzyOld)
		if occurrences > 1 {
			if len(pending) == 1 {
				return chat.ToolOutput{}, fmt.Errorf("Found %d occurrences of the text in %s. The text must be unique. Please provide more context to make it unique.", occurrences, displayPath)
			}
			return chat.ToolOutput{}, fmt.Errorf("Found %d occurrences of edits[%d] in %s. Each oldText must be unique. Please provide more context to make it unique.", occurrences, edit.index, displayPath)
		}
		replacements = append(replacements, editReplacement{start: start, end: start + len(old), text: edit.newText, index: edit.index})
	}
	sort.Slice(replacements, func(i, j int) bool { return replacements[i].start < replacements[j].start })
	for i := 1; i < len(replacements); i++ {
		if replacements[i-1].end > replacements[i].start {
			return chat.ToolOutput{}, fmt.Errorf("edits[%d] and edits[%d] overlap in %s. Merge them into one edit or target disjoint regions.", replacements[i-1].index, replacements[i].index, displayPath)
		}
	}
	writeReplacements := replacements
	if useFuzzyMatch {
		var err error
		writeReplacements, err = widenFuzzyEditReplacements(normalized, replacementBase, replacements)
		if err != nil {
			return chat.ToolOutput{}, err
		}
	}
	newContent := applyEditReplacements(normalized, writeReplacements)
	if newContent == normalized {
		if len(pending) == 1 {
			return chat.ToolOutput{}, fmt.Errorf("No changes made to %s. The replacement produced identical content. This might indicate an issue with special characters or the text not existing as expected.", displayPath)
		}
		return chat.ToolOutput{}, fmt.Errorf("No changes made to %s. The replacements produced identical content.", displayPath)
	}
	details := editDiff(displayPath, normalized, newContent)
	detailsJSON, err := json.Marshal(details)
	if err != nil {
		return chat.ToolOutput{}, err
	}
	newContent = applyPiEditsToOriginal(content, offsets, writeReplacements)
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	if err := os.WriteFile(path, []byte(bom+newContent), st.Mode().Perm()); err != nil {
		return chat.ToolOutput{}, err
	}
	if err := ctx.Err(); err != nil {
		return chat.ToolOutput{}, err
	}
	return chat.ToolOutput{Text: fmt.Sprintf("Successfully replaced %d block(s) in %s.", len(replacements), displayPath), Details: detailsJSON, Preview: details.Diff}, nil
}

func applyEditReplacements(content string, replacements []editReplacement) string {
	var out strings.Builder
	position := 0
	for _, r := range replacements {
		if r.start < position {
			return content
		}
		out.WriteString(content[position:r.start])
		out.WriteString(r.text)
		position = r.end
	}
	out.WriteString(content[position:])
	return out.String()
}

func countEditOccurrences(content, text string) int {
	count := 0
	for {
		i := strings.Index(content, text)
		if i < 0 {
			return count
		}
		count++
		content = content[i+len(text):]
	}
}

func normalizeEditForFuzzyMatch(text string) string {
	text = norm.NFKC.String(text)
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRightFunc(line, unicode.IsSpace)
	}
	text = strings.Join(lines, "\n")
	return strings.Map(func(r rune) rune {
		switch r {
		case '\u2018', '\u2019', '\u201a', '\u201b':
			return '\''
		case '\u201c', '\u201d', '\u201e', '\u201f':
			return '"'
		case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
			return '-'
		case '\u00a0', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2007', '\u2008', '\u2009', '\u200a', '\u202f', '\u205f', '\u3000':
			return ' '
		default:
			return r
		}
	}, text)
}

func widenFuzzyEditReplacements(original, content string, replacements []editReplacement) ([]editReplacement, error) {
	type lineSpan struct{ start, end int }
	lineSpans := func(text string) []lineSpan {
		var spans []lineSpan
		start := 0
		for start < len(text) {
			end := strings.IndexByte(text[start:], '\n')
			if end < 0 {
				spans = append(spans, lineSpan{start, len(text)})
				break
			}
			end += start + 1
			spans = append(spans, lineSpan{start, end})
			start = end
		}
		return spans
	}
	originalLines, contentLines := lineSpans(original), lineSpans(content)
	if len(originalLines) != len(contentLines) {
		return nil, errors.New("cannot preserve unchanged lines after fuzzy edit")
	}
	type editGroup struct {
		startLine int
		endLine   int
		edits     []editReplacement
	}
	var groups []editGroup
	for _, replacement := range replacements {
		startLine := -1
		for i, line := range contentLines {
			if replacement.start >= line.start && replacement.start < line.end {
				startLine = i
				break
			}
		}
		if startLine < 0 {
			return nil, errors.New("fuzzy edit range is outside the file")
		}
		endLine := startLine
		for endLine < len(contentLines) && contentLines[endLine].end < replacement.end {
			endLine++
		}
		if endLine >= len(contentLines) {
			return nil, errors.New("fuzzy edit range is outside the file")
		}
		endLine++
		if len(groups) > 0 && startLine < groups[len(groups)-1].endLine {
			group := &groups[len(groups)-1]
			group.endLine = max(group.endLine, endLine)
			group.edits = append(group.edits, replacement)
			continue
		}
		groups = append(groups, editGroup{startLine: startLine, endLine: endLine, edits: []editReplacement{replacement}})
	}
	var widened []editReplacement
	for _, group := range groups {
		fuzzyStart := contentLines[group.startLine].start
		fuzzyEnd := contentLines[group.endLine-1].end
		local := make([]editReplacement, len(group.edits))
		for i, replacement := range group.edits {
			local[i] = editReplacement{start: replacement.start - fuzzyStart, end: replacement.end - fuzzyStart, text: replacement.text, index: replacement.index}
		}
		originalStart := originalLines[group.startLine].start
		originalEnd := originalLines[group.endLine-1].end
		widened = append(widened, editReplacement{start: originalStart, end: originalEnd, text: applyEditReplacements(content[fuzzyStart:fuzzyEnd], local), index: group.edits[0].index})
	}
	return widened, nil
}

func parsePiEditArguments(obj map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
	var edits []map[string]json.RawMessage
	raw := obj["edits"]
	if len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := json.Unmarshal(raw, &edits); err == nil && len(edits) > 0 {
			return edits, nil
		}
		var single map[string]json.RawMessage
		if err := json.Unmarshal(raw, &single); err == nil && single != nil {
			edits = []map[string]json.RawMessage{single}
		} else {
			var encoded string
			if json.Unmarshal(raw, &encoded) != nil || json.Unmarshal([]byte(encoded), &edits) != nil {
				if json.Unmarshal([]byte(encoded), &single) != nil || single == nil {
					return nil, errors.New("invalid edits argument")
				}
				edits = []map[string]json.RawMessage{single}
			}
		}
	}
	if legacyOld, ok := obj["oldText"]; ok {
		if _, hasNew := obj["newText"]; hasNew {
			edits = append(edits, map[string]json.RawMessage{"oldText": legacyOld, "newText": obj["newText"]})
		}
	}
	if len(edits) == 0 {
		return nil, errors.New("no edits supplied")
	}
	return edits, nil
}

func normalizeEditContent(content string) (string, []int) {
	normalized := make([]byte, 0, len(content))
	offsets := make([]int, 1, len(content)+1)
	for index := 0; index < len(content); {
		if content[index] == '\r' {
			normalized = append(normalized, '\n')
			if index+1 < len(content) && content[index+1] == '\n' {
				index += 2
			} else {
				index++
			}
			offsets = append(offsets, index)
			continue
		}
		normalized = append(normalized, content[index])
		index++
		offsets = append(offsets, index)
	}
	return string(normalized), offsets
}

func applyPiEditsToOriginal(content string, offsets []int, replacements []editReplacement) string {
	var result strings.Builder
	endsWithCR := false
	push := func(part string) {
		if part == "" {
			return
		}
		if endsWithCR && part[0] == '\n' {
			// Keep both line breaks when deleting text between a lone CR and an LF.
			result.WriteByte('\n')
		}
		result.WriteString(part)
		endsWithCR = part[len(part)-1] == '\r'
	}
	position := 0
	for _, replacement := range replacements {
		start, end := offsets[replacement.start], offsets[replacement.end]
		push(content[position:start])
		ending := "\n"
		if lineFeed := strings.IndexByte(content[start:], '\n'); lineFeed >= 0 {
			if start+lineFeed > 0 && content[start+lineFeed-1] == '\r' {
				ending = "\r\n"
			}
		} else if lineFeed := strings.LastIndexByte(content[:start], '\n'); lineFeed >= 0 && lineFeed > 0 && content[lineFeed-1] == '\r' {
			ending = "\r\n"
		} else if strings.Contains(content, "\r") && !strings.Contains(content, "\n") {
			ending = "\r"
		}
		if ending != "\n" {
			push(strings.ReplaceAll(replacement.text, "\n", ending))
		} else {
			push(replacement.text)
		}
		position = end
	}
	push(content[position:])
	return result.String()
}

// shellCapture retains bounded memory while spooling complete output to disk.
// exec serializes writes because stdout and stderr share this writer.
type shellCapture struct {
	mu        sync.Mutex
	file      *os.File
	tail      []byte
	truncated bool
}

func (c *shellCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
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

func (c *shellCapture) snapshot() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.ToValidUTF8(string(c.tail), "�")
}

func runShellTool(ctx context.Context, raw string) (string, error) {
	return runShellToolWithUpdates(ctx, raw, nil)
}

func runShellToolWithUpdates(ctx context.Context, raw string, update func(string)) (string, error) {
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
	stopUpdates := make(chan struct{})
	updatesDone := make(chan struct{})
	if update != nil {
		go func() {
			defer close(updatesDone)
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopUpdates:
					return
				case <-ticker.C:
					if snapshot := capture.snapshot(); snapshot != "" {
						update(snapshot)
					}
				}
			}
		}()
	}
	runErr := cmd.Run()
	if update != nil {
		close(stopUpdates)
		<-updatesDone
	}
	closeErr := file.Close()
	text := capture.snapshot()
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
