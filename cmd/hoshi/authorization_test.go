package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
)

func TestReadonlyAuthorizationDoesNotGateOutsideReadAccess(t *testing.T) {
	a := app{cfg: store.Settings{Harness: store.HarnessReadOnly}}
	if err := a.authorizeFullTool(context.Background(), chat.ToolCall{Name: "read", Arguments: `{"path":"/etc/hosts"}`}); err != nil {
		t.Fatal(err)
	}
}

func TestFullAuthorizationRequiresApprovalOutsideAndForRiskyShell(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err = os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	a := app{cfg: store.Settings{Harness: store.HarnessFull}}
	cases := []chat.ToolCall{{Name: "write", Arguments: `{"path":"inside.txt","content":"ok"}`}, {Name: "shell", Arguments: `{"command":"ls -la"}`}, {Name: "write", Arguments: `{"path":"` + filepath.Join(outside, "outside.txt") + `","content":"no"}`}, {Name: "shell", Arguments: `{"command":"rm -rf build"}`}}
	if err := a.authorizeFullTool(context.Background(), cases[0]); err != nil {
		t.Fatalf("inside write should not prompt: %v", err)
	}
	if err := a.authorizeFullTool(context.Background(), cases[1]); err != nil {
		t.Fatalf("read-only shell should not prompt: %v", err)
	}
	for _, call := range cases[2:] {
		if err := a.authorizeFullTool(context.Background(), call); err == nil || !strings.Contains(err.Error(), "no interactive approval") {
			t.Fatalf("expected fail-closed authorization for %s: %v", call.Name, err)
		}
	}
}

func TestFullAuthorizationUsesSymlinkDestination(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	old, _ := os.Getwd()
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, "outside-link"); err != nil {
		t.Skip(err)
	}
	path := filepath.Join(root, "outside-link", "target.txt")
	resolved, err := resolveAuthorizationPath(path)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		t.Fatal(err)
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("symlink target classified as inside: %s", resolved)
	}
}

func TestApprovalCallbackCancelsBeforeMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outside.txt")
	_, err := fullToolHandlerWithApproval(context.Background(), chat.ToolCall{Name: "write", Arguments: `{"path":"` + path + `","content":"x"}`}, func(context.Context, chat.ToolCall) error { return errors.New("denied") })
	if err == nil {
		t.Fatal("expected denial")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("denied write happened: %v", err)
	}
}

func TestFullApprovalLabelUsesCheckedLines(t *testing.T) {
	a := app{lang: "en"}
	got := a.fullApprovalLabel("shell", "rm -rf build", "destructive pattern requires approval")
	want := "✓ Full harness approval\n✓ shell · rm -rf build\n  destructive pattern requires approval"
	if got != want {
		t.Fatalf("approval label = %q, want %q", got, want)
	}
	zh := app{lang: "zh"}
	if got := zh.fullApprovalLabel("shell", "rm -rf build", ""); got != "✓ 完整工具权限审批\n✓ shell · rm -rf build" {
		t.Fatalf("approval label without reason = %q", got)
	}
}
