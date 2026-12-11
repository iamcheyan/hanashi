package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/store"
)

const maxPiSessionSize = 64 << 20

type piEntry struct {
	ID        string          `json:"id"`
	Parent    *string         `json:"parentId"`
	Version   int             `json:"version"`
	Timestamp string          `json:"timestamp"`
	Name      string          `json:"name"`
	Type      string          `json:"type"`
	Message   json.RawMessage `json:"message"`
}

type piMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Model   string          `json:"model"`
	Stop    string          `json:"stopReason"`
}

type piText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func readPiSession(r io.Reader, fallbackModel string) (string, []store.Turn, error) {
	limit := &io.LimitedReader{R: r, N: maxPiSessionSize + 1}
	scanner := bufio.NewScanner(limit)
	scanner.Buffer(make([]byte, 64*1024), 16<<20)
	entries := make(map[string]piEntry)
	var leaf string
	headerSeen := false
	for line := 1; scanner.Scan(); line++ {
		data := bytes.TrimSpace(scanner.Bytes())
		if len(data) == 0 {
			continue
		}
		if !utf8.Valid(data) {
			return "", nil, fmt.Errorf("invalid Pi JSONL at line %d", line)
		}
		var entry piEntry
		if err := json.Unmarshal(data, &entry); err != nil {
			return "", nil, fmt.Errorf("invalid Pi JSONL at line %d: %w", line, err)
		}
		if !headerSeen {
			if entry.Type != "session" || entry.Version != 3 {
				return "", nil, errors.New("expected a Pi version 3 JSONL session")
			}
			headerSeen = true
			continue
		}
		if entry.ID == "" || entry.Type == "" || entry.Type == "session" {
			return "", nil, fmt.Errorf("invalid Pi entry at line %d", line)
		}
		if _, exists := entries[entry.ID]; exists {
			return "", nil, fmt.Errorf("duplicate Pi entry ID at line %d", line)
		}
		if entry.Parent != nil && *entry.Parent != "" {
			if _, exists := entries[*entry.Parent]; !exists {
				return "", nil, fmt.Errorf("unknown Pi parent at line %d", line)
			}
		}
		entries[entry.ID], leaf = entry, entry.ID
	}
	if limit.N == 0 {
		return "", nil, errors.New("Pi session exceeds 64 MiB")
	}
	if err := scanner.Err(); err != nil {
		return "", nil, fmt.Errorf("read Pi session: %w", err)
	}
	if !headerSeen {
		return "", nil, errors.New("empty Pi session")
	}
	var branch []piEntry
	for leaf != "" {
		entry := entries[leaf]
		branch = append(branch, entry)
		if entry.Parent == nil {
			break
		}
		leaf = *entry.Parent
	}
	for left, right := 0, len(branch)-1; left < right; left, right = left+1, right-1 {
		branch[left], branch[right] = branch[right], branch[left]
	}
	var name string
	var turns []store.Turn
	var current store.Turn
	var replies []string
	flush := func() {
		if strings.TrimSpace(current.User) != "" && len(replies) > 0 {
			current.Assistant = strings.Join(replies, "\n")
			turns = append(turns, current)
		}
		current, replies = store.Turn{}, nil
	}
	for _, entry := range branch {
		if entry.Type == "session_info" {
			name = entry.Name
		}
		if entry.Type != "message" {
			continue
		}
		var message piMessage
		if err := json.Unmarshal(entry.Message, &message); err != nil {
			return "", nil, fmt.Errorf("invalid Pi message: %w", err)
		}
		if message.Role != "user" && message.Role != "assistant" {
			continue
		}
		if message.Stop == "error" || message.Stop == "aborted" {
			continue
		}
		body, err := piMessageText(message.Content)
		if err != nil {
			return "", nil, err
		}
		if message.Role == "user" {
			flush()
			current = store.Turn{User: body, Model: fallbackModel, Timestamp: entry.Timestamp, Status: "complete"}
			if current.Timestamp == "" {
				current.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
			}
		} else if current.User != "" && strings.TrimSpace(body) != "" {
			replies = append(replies, body)
			if message.Model != "" {
				current.Model = message.Model
			}
		}
	}
	flush()
	if len(turns) == 0 {
		return "", nil, errors.New("Pi session contains no complete text exchanges")
	}
	return name, turns, nil
}

func piMessageText(content json.RawMessage) (string, error) {
	if len(content) == 0 || string(content) == "null" {
		return "", nil
	}
	var plain string
	if err := json.Unmarshal(content, &plain); err == nil {
		return plain, nil
	}
	var blocks []piText
	if err := json.Unmarshal(content, &blocks); err != nil {
		return "", fmt.Errorf("unsupported Pi message content: %w", err)
	}
	var text strings.Builder
	for _, block := range blocks {
		if block.Type == "text" && block.Text != "" {
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.WriteString(block.Text)
		}
	}
	return text.String(), nil
}

func ReadPiSession(path string) (store.Session, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPiSessionSize {
		return store.Session{}, errors.New("Pi session is unavailable or too large")
	}
	file, err := os.Open(path)
	if err != nil {
		return store.Session{}, err
	}
	defer file.Close()
	name, turns, err := readPiSession(file, "")
	if err != nil {
		return store.Session{}, err
	}
	if name == "" {
		name = sessionTitle(clean(turns[0].User))
	}
	if name == "" {
		name = "Pi session"
	}
	return store.Session{ID: "pi-" + filepath.Base(path), Name: name, Model: turns[len(turns)-1].Model, Turns: turns}, nil
}

func importPiFile(path string, history store.Store, model string) (store.Session, error) {
	info, err := os.Stat(path)
	if err != nil {
		return store.Session{}, err
	}
	if !info.Mode().IsRegular() {
		return store.Session{}, errors.New("Pi session must be a regular file")
	}
	if info.Size() > maxPiSessionSize {
		return store.Session{}, errors.New("Pi session exceeds 64 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return store.Session{}, err
	}
	defer file.Close()
	name, turns, err := readPiSession(file, model)
	if err != nil {
		return store.Session{}, err
	}
	name = sessionTitle(clean(name))
	if name == "" {
		name = sessionTitle(clean(turns[0].User))
	}
	if name == "" {
		name = "Imported from Pi"
	}
	if model == "" {
		model = turns[len(turns)-1].Model
	}
	return history.ImportText(name, model, turns)
}
