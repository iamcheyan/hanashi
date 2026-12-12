package main

import (
	"github.com/iamcheyan/hoshi/internal/pimsg"
	"github.com/iamcheyan/hoshi/internal/store"
	"testing"
)

func TestContextProjectionDebug(t *testing.T) {
	s := store.Store{Root: t.TempDir(), PiDir: t.TempDir(), Enabled: true}
	session := s.New("test", "mlx-community/Qwen4-35B-A3B-6bit")
	if session.InitError != nil {
		t.Fatal(session.InitError)
	}
	if session.Pi == nil {
		t.Fatal("Pi is nil")
	}
	t.Logf("path=%q", session.Pi.Path())
	if _, err := session.Pi.AppendMessage(pimsg.Message{Role: pimsg.RoleUser, Content: []byte(`"hello"`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Pi.AppendMessage(pimsg.Message{Role: pimsg.RoleAssistant, Content: []byte(`"hi"`), StopReason: pimsg.StopStop, Usage: &pimsg.Usage{Input: 10, Output: 2, TotalTokens: 12}}); err != nil {
		t.Fatal(err)
	}
	branch := session.Pi.ActiveBranch()
	projected := session.Pi.Project()
	t.Logf("before: entries=%d projected_entries=%d messages=%d tokens=%d valid=%v", len(branch), len(projected.Entries), len(projected.Messages), store.PiProjectedTokens(projected, branch), hasPostCompactionUsage(branch, projected))
	if _, err := session.Pi.AppendCompaction("summary", projected.Entries[len(projected.Entries)-1].Entry.ID, store.PiProjectedTokens(projected, branch), nil, nil, false); err != nil {
		t.Fatal(err)
	}
	branch = session.Pi.ActiveBranch()
	projected = session.Pi.Project()
	t.Logf("after: entries=%d projected_entries=%d messages=%d tokens=%d valid=%v", len(branch), len(projected.Entries), len(projected.Messages), store.PiProjectedTokens(projected, branch), hasPostCompactionUsage(branch, projected))
}
