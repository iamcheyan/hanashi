package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/iamcheyan/hoshi/internal/store"
)

// Pi groups sessions under a directory derived from the absolute working directory.
func piProjectRoot(home, cwd string) string {
	name := "--" + strings.TrimPrefix(strings.ReplaceAll(filepath.Clean(cwd), string(filepath.Separator), "-"), "-") + "--"
	return filepath.Join(home, ".pi", "agent", "sessions", name)
}

func listPiSessions(root string) []store.Session {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var sessions []store.Session
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		if session, err := loadPiSession(root, entry.Name()); err == nil {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func loadPiSession(root, id string) (store.Session, error) {
	if filepath.Base(id) != id || !strings.HasSuffix(id, ".jsonl") {
		return store.Session{}, os.ErrNotExist
	}
	return ReadPiSession(filepath.Join(root, id))
}
