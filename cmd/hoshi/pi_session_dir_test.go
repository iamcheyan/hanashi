package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	pisession "github.com/iamcheyan/hoshi/internal/session"
)

func piSessionFixture(cwd string) []byte {
	return []byte(`{"type":"session","id":"fixture-session","version":3,"cwd":"` + filepath.ToSlash(cwd) + `","timestamp":"2026-12-11T12:00:00Z"}
{"type":"message","id":"u","timestamp":"2026-12-11T12:01:00Z","message":{"role":"user","content":"Current Pi work"}}
{"type":"message","id":"a","parentId":"u","timestamp":"2026-12-11T12:02:00Z","message":{"role":"assistant","content":"Pi response"}}
`)
}

// chdirProject isolates cwd, HOME and the Pi environment variables that can
// redirect where sessions are stored.
func chdirProject(t *testing.T) string {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	return root
}

func TestCurrentProjectPiSessionsFromDefaultRoot(t *testing.T) {
	root := chdirProject(t)
	if got, want := hoshiSessionDir(""), pisession.DefaultDir(root, ""); got != want {
		t.Fatalf("Hoshi default session directory = %q, want Pi directory %q", got, want)
	}
	piRoot := piProjectRoot(os.Getenv("HOME"), root)
	if err := os.MkdirAll(piRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piRoot, "current.jsonl"), piSessionFixture(root), 0600); err != nil {
		t.Fatal(err)
	}
	sessions := currentProjectPiSessions("")
	if len(sessions) != 1 || !strings.HasPrefix(sessions[0].ID, "pi-") || sessions[0].Updated == "" {
		t.Fatalf("sessions=%+v", sessions)
	}
	if !piSessionMatches(sessions[0], "current pi work") {
		t.Fatal("search cannot find Pi conversation")
	}
}

func TestPiSessionDirOverridesAreSearched(t *testing.T) {
	root := chdirProject(t)
	// Pi may relocate all sessions through the documented environment override.
	override := filepath.Join(t.TempDir(), "relocated")
	if err := os.MkdirAll(override, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(override, "env.jsonl"), piSessionFixture(root), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", override)
	sessions := currentProjectPiSessions("")
	if len(sessions) != 1 || !strings.HasPrefix(sessions[0].ID, "pi-") {
		t.Fatalf("environment sessionDir was not searched: %+v", sessions)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")

	// A project .pi/settings.json sessionDir takes precedence for this project.
	project := filepath.Join(t.TempDir(), "project-sessions")
	if err := os.MkdirAll(filepath.Join(root, ".pi"), 0700); err != nil {
		t.Fatal(err)
	}
	settings := `{"sessionDir":"` + filepath.ToSlash(project) + `"}`
	if err := os.WriteFile(filepath.Join(root, ".pi", "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "proj.jsonl"), piSessionFixture(root), 0600); err != nil {
		t.Fatal(err)
	}
	sessions = currentProjectPiSessions("")
	if len(sessions) != 1 || sessions[0].Name != "Current Pi work" {
		t.Fatalf("project sessionDir was not searched: %+v", sessions)
	}
}

func TestPiSessionRootsIgnoreForeignProjectSessions(t *testing.T) {
	root := chdirProject(t)
	override := t.TempDir()
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", override)
	if err := os.WriteFile(filepath.Join(override, "other.jsonl"), piSessionFixture(filepath.Join(t.TempDir(), "elsewhere")), 0600); err != nil {
		t.Fatal(err)
	}
	if sessions := currentProjectPiSessions(""); len(sessions) != 0 {
		t.Fatalf("foreign project sessions leaked in: %+v", sessions)
	}
	if roots := piSessionRoots(root); len(roots) == 0 {
		t.Fatal("expected at least the default and override roots")
	}
}
