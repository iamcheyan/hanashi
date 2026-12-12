package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestSessionChoiceMarksSourceAndShowsRightAlignedTime(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	hoshi := store.Session{ID: "pi-native", Name: "Local work", Model: "m1", Updated: "2026-12-11T11:45:00Z",
		Turns: []store.Turn{{User: "question", Assistant: "answer"}}}
	pi := store.Session{ID: "pi-nested-Zm9v", ExternalPi: true, Name: "PI TEST", Model: "m2", Updated: "2026-12-11T09:00:00Z"}

	got := sessionChoice(hoshi, hoshi.ID, now)
	if !strings.HasPrefix(got.Label, "[Hoshi] ") || !strings.Contains(got.Label, "●") || got.Right != "15m" {
		t.Fatalf("Hoshi row = %+v", got)
	}
	if !strings.Contains(got.Search, "question") || !strings.Contains(got.Search, "answer") {
		t.Fatalf("transcript text missing from search: %q", got.Search)
	}
	if strings.Contains(got.Label, "\x00") {
		t.Fatalf("label must not carry the right-hint separator: %q", got.Label)
	}

	got = sessionChoice(pi, "abc123", now)
	if !strings.HasPrefix(got.Label, "[Pi] ") || strings.Contains(got.Label, "●") || got.Right != "3h" {
		t.Fatalf("Pi row = %+v", got)
	}
	// Pi sessions from older formats may not carry timestamps; the row must
	// still render instead of showing an empty right column.
	got = sessionChoice(store.Session{ID: "pi-x", Name: "Unknown time"}, "", now)
	if got.Right != "" {
		t.Fatalf("missing timestamp produced hint %q", got.Right)
	}
}

func TestPiSessionMatchesTranscriptForResumeSearch(t *testing.T) {
	pi := store.Session{ID: "pi-a", Name: "PI TEST", Turns: []store.Turn{{User: "介绍这个仓库", Assistant: "回答"}}}
	if !piSessionMatches(pi, "介绍") {
		t.Fatal("Pi resume search should match transcript text")
	}
	if piSessionMatches(pi, "absent") {
		t.Fatal("unexpected match")
	}
}

func TestResumeSessionsKeepsPiWhenHistoryDisabled(t *testing.T) {
	root := chdirProject(t)
	piRoot := piProjectRoot(os.Getenv("HOME"), root)
	if err := os.MkdirAll(piRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piRoot, "off.jsonl"), piSessionFixture(root), 0600); err != nil {
		t.Fatal(err)
	}
	// History disabled: the recorded-session lookup fails, but Pi files remain.
	a := &app{cfg: store.Settings{History: false}, history: store.Store{Root: filepath.Join(root, "hist"), Enabled: false}}
	sessions, err := a.resumeSessions("", false)
	if err != nil {
		t.Fatalf("resume with disabled history: %v", err)
	}
	if len(sessions) != 1 || !strings.HasPrefix(sessions[0].ID, "pi-") {
		t.Fatalf("sessions=%+v", sessions)
	}

	// Other history errors still surface instead of being silently ignored.
	broken := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(broken, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	a.history = store.Store{Root: broken, Enabled: true}
	a.cfg.History = true
	if _, err := a.resumeSessions("", false); err == nil {
		t.Fatal("expected a history error to surface")
	}
}
