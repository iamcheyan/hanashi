package main

import (
	"os"
	"path/filepath"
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
	piRoot := piProjectRoot(home, root)
	if err := os.MkdirAll(piRoot, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("{\"type\":\"session\",\"version\":3}\n{\"type\":\"message\",\"id\":\"u\",\"message\":{\"role\":\"user\",\"content\":\"Current Pi work\"}}\n{\"type\":\"message\",\"id\":\"a\",\"parentId\":\"u\",\"message\":{\"role\":\"assistant\",\"content\":\"Pi response\"}}\n")
	if err := os.WriteFile(filepath.Join(piRoot, "current.jsonl"), data, 0600); err != nil {
		t.Fatal(err)
	}
	sessions := currentProjectPiSessions("")
	if len(sessions) != 1 || sessions[0].ID != "pi-current.jsonl" {
		t.Fatalf("sessions=%+v", sessions)
	}
	if !piSessionMatches(sessions[0], "current pi work") {
		t.Fatal("search cannot find Pi conversation")
	}
}
