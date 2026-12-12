package main

import (
	"context"
	"runtime"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
)

func toolCall(name, args string) chat.ToolCall { return chat.ToolCall{Name: name, Arguments: args} }

func TestAssessShellCommandAllowsOnlyLiteralReadOnlyCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX classification")
	}
	for _, command := range []string{
		"ls -la", "cat README.md", "grep -rn TODO .", "rg --files",
		"git status", "git diff --stat", "git log --oneline -5",
		"echo 'hello world'", "wc -l file.txt", "pwd",
		"cd /home/tetsuya && find . -maxdepth 2 -type f",
		"rg TODO . | head -20", "ls; git status",
		"echo 'rm -rf build'", "go test ./...", "go build ./cmd/hoshi", "env FOO=1 ls",
	} {
		if risk := assessShellCommand(command); !risk.Safe {
			t.Errorf("read-only command %q required approval: %s", command, risk.Reason)
		}
	}
}

func TestAssessShellCommandRequiresApprovalForRiskyOrUnknownCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX classification")
	}
	for _, command := range []string{
		"rm -rf build", "mv a b", "dd if=/dev/zero of=x", "chmod 777 file",
		"sudo ls", "curl https://example.com", "wget file",
		"ls > out.txt", "echo $(whoami)", "echo `id`",
		"ls; rm -rf x", "ls && rm x", "for f in *; do echo $f; done",
		"git branch new-branch", "git branch -D branch", "git tag new-tag", "git tag -d tag",
		"git push", "git checkout main", "git config user.name x",
		"git log --exec=sh status", "git -c core.pager=sh log", "git --git-dir=/tmp log",
		"make build", "python script.py", "bash -c ls",
		"./script.sh", "/bin/ls", "FOO=1 ls", "unknown-tool --flag",
		"ls 'unterminated", "cat a \\ b",
		"sed -i s/a/b/ file", "sort -o out file", "grep --pre 'sh' x", "find . -delete",
		"env -S 'ls' sh", "env sh -c 'rm -rf build'",
		"go run ./cmd/hoshi", "go clean -cache", "ls &",
	} {
		if risk := assessShellCommand(command); risk.Safe {
			t.Errorf("risky command %q was classified safe", command)
		}
	}
}

func TestAuthorizeFullToolSkipsApprovalForReadOnlyShell(t *testing.T) {
	a := app{cfg: store.Settings{Harness: store.HarnessFull}}
	if err := a.authorizeFullTool(context.Background(), toolCall("shell", `{"command":"ls -la"}`)); err != nil {
		t.Fatalf("read-only shell should not prompt: %v", err)
	}
	if err := a.authorizeFullTool(context.Background(), toolCall("shell", `{"command":"rm -rf build"}`)); err == nil {
		t.Fatal("destructive shell must prompt")
	}
}
