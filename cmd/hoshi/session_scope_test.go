package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func newScopedSession(t *testing.T, history store.Store, name, cwd string) store.Session {
	t.Helper()
	session := history.New(name, "test-model")
	session.Cwd = cwd
	if err := history.State(&session); err != nil {
		t.Fatal(err)
	}
	if err := history.SaveTurn(&session, store.Turn{User: "q-" + name, Assistant: "a-" + name, Status: "complete"}, nil); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestResumeListsOnlyCurrentDirectoryHistory(t *testing.T) {
	root := chdirProject(t)
	history := store.Store{Root: filepath.Join(root, "history"), Enabled: true}
	here := newScopedSession(t, history, "here", root)
	other := newScopedSession(t, history, "other", t.TempDir())
	legacy := history.New("legacy", "test-model")
	if err := history.State(&legacy); err != nil {
		t.Fatal(err)
	}

	a := &app{cfg: store.Settings{History: true}, history: history, session: here}
	sessions, err := a.resumeSessions("", false)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, s := range sessions {
		ids[s.ID] = true
	}
	if len(sessions) != 1 || !ids[here.ID] {
		t.Fatalf("resume leaked other projects: %+v", sessions)
	}

	// /resume --all keeps the escape hatch for sessions from other projects.
	sessions, err = a.resumeSessions("", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 || !containsSession(sessions, other.ID) || !containsSession(sessions, legacy.ID) {
		t.Fatalf("resume --all = %+v", sessions)
	}

	// The active legacy session stays visible so the picker can mark it.
	a.session = legacy
	sessions, err = a.resumeSessions("", false)
	if err != nil || !containsSession(sessions, legacy.ID) || containsSession(sessions, other.ID) {
		t.Fatalf("active legacy session handling = %+v, %v", sessions, err)
	}
}

func containsSession(sessions []store.Session, id string) bool {
	for _, s := range sessions {
		if s.ID == id {
			return true
		}
	}
	return false
}

func TestPiSessionBrowseFallsBackWithoutPluginPolicy(t *testing.T) {
	// A missing vim-browser plugin must not block opening Pi sessions.
	policy := terminal.DefaultBrowserPolicy()
	if _, err := terminal.ParseBrowserPolicy(mustJSONPolicy(t, policy)); err != nil {
		t.Fatalf("default policy is not valid: %v", err)
	}

	editor := terminal.New(nil, io.Discard)
	a := &app{editor: editor, out: io.Discard, lang: "en", session: store.Session{ID: "local"}}
	a.browsePiSession(store.Session{ID: "pi-x", Name: "Pi", Turns: []store.Turn{{User: "u", Assistant: "a"}}})
	if editor.BrowserPolicy != nil {
		t.Fatal("temporary fallback policy was not restored")
	}
}

func mustJSONPolicy(t *testing.T, policy terminal.BrowserPolicy) []byte {
	t.Helper()
	var b strings.Builder
	b.WriteString(`{"bindings":{`)
	first := true
	for key, action := range policy.Bindings {
		if !first {
			b.WriteString(",")
		}
		first = false
		b.WriteString(strconvQuote(key) + ":" + strconvQuote(action))
	}
	b.WriteString(`}}`)
	return []byte(b.String())
}

func strconvQuote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func TestSessionCwdPersists(t *testing.T) {
	root := t.TempDir()
	history := store.Store{Root: filepath.Join(root, "history"), Enabled: true}
	session := history.New("scoped", "m")
	session.Cwd = root
	if err := history.State(&session); err != nil {
		t.Fatal(err)
	}
	loaded, err := history.Load(session.ID)
	if err != nil || loaded.Cwd != root {
		t.Fatalf("cwd roundtrip: %q %v", loaded.Cwd, err)
	}
	if _, err := os.Stat(filepath.Join(root, "history")); err != nil {
		t.Fatal(err)
	}
}
