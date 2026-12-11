package main

import (
	"encoding/base64"
	"io/fs"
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
	var sessions []store.Session
	_ = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry == nil || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			return nil
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return nil
		}
		id := rel
		if filepath.Dir(rel) != "." || strings.HasPrefix(rel, "nested-") {
			id = "nested-" + base64.RawURLEncoding.EncodeToString([]byte(filepath.ToSlash(rel)))
		}
		if session, err := loadPiSession(root, id); err == nil {
			sessions = append(sessions, session)
		}
		return nil
	})
	return sessions
}

func loadPiSession(root, id string) (store.Session, error) {
	rel := id
	if strings.HasPrefix(id, "nested-") {
		decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(id, "nested-"))
		if err != nil {
			return store.Session{}, os.ErrNotExist
		}
		rel = filepath.FromSlash(string(decoded))
		if filepath.Dir(rel) == "." && !strings.HasPrefix(rel, "nested-") {
			return store.Session{}, os.ErrNotExist
		}
	} else if filepath.Base(id) != id {
		return store.Session{}, os.ErrNotExist
	}
	if !fs.ValidPath(filepath.ToSlash(rel)) || !strings.HasSuffix(rel, ".jsonl") || filepath.IsAbs(rel) || strings.Contains(rel, "\\") {
		return store.Session{}, os.ErrNotExist
	}
	path := filepath.Join(root, rel)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return store.Session{}, os.ErrNotExist
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return store.Session{}, os.ErrNotExist
	}
	inside, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return store.Session{}, os.ErrNotExist
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return store.Session{}, os.ErrNotExist
	}
	session, err := ReadPiSession(resolved)
	if err == nil {
		session.ID = "pi-" + id
	}
	return session, err
}
