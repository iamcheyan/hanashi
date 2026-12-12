package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCurrentProjectPiSessionsFoundWhenWebSettingOff(t *testing.T) {
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	piRoot := piProjectRoot(home, root)
	if err := os.MkdirAll(piRoot, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("{\"type\":\"session\",\"id\":\"fixture-session\",\"version\":3,\"cwd\":\"" + filepath.ToSlash(root) + "\",\"timestamp\":\"2026-12-11T12:00:00Z\"}\n{\"type\":\"message\",\"id\":\"u\",\"timestamp\":\"2026-12-11T12:01:00Z\",\"message\":{\"role\":\"user\",\"content\":\"Current Pi work\"}}\n{\"type\":\"message\",\"id\":\"a\",\"parentId\":\"u\",\"timestamp\":\"2026-12-11T12:02:00Z\",\"message\":{\"role\":\"assistant\",\"content\":\"Pi response\"}}\n")
	if err := os.WriteFile(filepath.Join(piRoot, "current.jsonl"), data, 0600); err != nil {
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
