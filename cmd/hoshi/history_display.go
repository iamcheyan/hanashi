package main

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// historyPrompt replaces embedded file snapshots with the same compact label
// shown by the prompt editor, keeping long file contents out of transcripts.
func historyPrompt(prompt string) string {
	const opener = "<file path="
	const separator = ">\n"
	const closer = "\n</file>"
	var display strings.Builder
	for len(prompt) > 0 {
		start := strings.Index(prompt, opener)
		if start < 0 {
			display.WriteString(prompt)
			break
		}
		display.WriteString(prompt[:start])
		headerStart := start + len(opener)
		headerEnd := strings.Index(prompt[headerStart:], separator)
		if headerEnd < 0 {
			display.WriteString(prompt[start:])
			break
		}
		headerEnd += headerStart
		path, err := strconv.Unquote(prompt[headerStart:headerEnd])
		if err != nil {
			display.WriteString(prompt[start : headerEnd+len(separator)])
			prompt = prompt[headerEnd+len(separator):]
			continue
		}
		blockEnd := strings.Index(prompt[headerEnd+len(separator):], closer)
		if blockEnd < 0 {
			display.WriteString(prompt[start:])
			break
		}
		blockEnd += headerEnd + len(separator) + len(closer)
		name := filepath.Base(strings.ReplaceAll(path, "\\", "/"))
		if utf8.RuneCountInString(name) > 32 {
			runes := []rune(name)
			name = "…" + string(runes[len(runes)-31:])
		}
		display.WriteString("[@" + name + "]")
		prompt = prompt[blockEnd:]
	}
	return display.String()
}
