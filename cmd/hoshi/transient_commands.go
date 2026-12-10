package main

import (
	"strings"
)

// transientUICommand returns true for slash commands that open a UI or report
// state without creating a conversational turn. They are one-shot controls,
// not prompt-history entries.
func transientUICommand(input string) bool {
	fields := strings.Fields(input)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return false
	}
	root := strings.ToLower(fields[0])
	root = strings.TrimSuffix(root, "@")
	switch root {
	case "/settings", "/model", "/thinking", "/export", "/import", "/copy", "/session", "/hotkeys", "/new", "/resume", "/vim", "/update", "/clear", "/history", "/search", "/show", "/tokens", "/config", "/help", "/?", "/quit", "/q":
		return true
	case "/name":
		return len(fields) == 1
	case "/eco":
		return len(fields) == 1 || len(fields) == 2 && (fields[1] == "on" || fields[1] == "off")
	case "/style":
		return len(fields) == 1 || len(fields) == 2 && (fields[1] == "brief" || fields[1] == "normal" || fields[1] == "detailed" || fields[1] == "chat-only")
	case "/lang":
		return len(fields) == 1 || len(fields) == 2 && (fields[1] == "zh" || fields[1] == "en" || fields[1] == "ja")
	case "/xerj":
		return len(fields) == 1
	case "/index":
		return len(fields) == 1 || len(fields) == 2 && (fields[1] == "enable" || fields[1] == "disable" || fields[1] == "status" || fields[1] == "build" || fields[1] == "clear")
	case "/rename":
		return len(fields) == 1 || len(fields) == 2
	default:
		return false
	}
}
