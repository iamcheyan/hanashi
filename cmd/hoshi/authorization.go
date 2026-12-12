package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
)

// authorizeFullTool prompts once per sensitive tool invocation. No persistent
// grant is recorded; if there is no interactive UI, the operation is denied.
func (a *app) authorizeFullTool(ctx context.Context, call chat.ToolCall) error {
	if a.cfg.Harness != store.HarnessFull {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch call.Name {
	case "shell":
		obj, err := fullToolObject(call.Arguments)
		if err != nil {
			return err
		}
		command, err := fullToolString(obj, "command")
		if err != nil {
			return err
		}
		risk := assessShellCommand(command)
		if risk.Safe {
			return nil
		}
		return a.confirmFullTool("shell", command, risk.Reason)
	case "write", "edit":
		obj, err := fullToolObject(call.Arguments)
		if err != nil {
			return err
		}
		raw, err := fullToolString(obj, "path")
		if err != nil {
			return err
		}
		path, err := filepath.Abs(expandPath(raw))
		if err != nil {
			return err
		}
		path, err = resolveAuthorizationPath(path)
		if err != nil {
			return err
		}
		root, err := os.Getwd()
		if err != nil {
			return err
		}
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return a.confirmFullTool(call.Name, path, "write outside the workspace")
		}
	}
	return ctx.Err()
}

// Resolve existing symlink ancestors before classifying a destination, so a
// path lexically inside the workspace cannot write through an outside link.
func resolveAuthorizationPath(path string) (string, error) {
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		suffix = append(suffix, filepath.Base(path))
		path = parent
	}
}

func (a *app) confirmFullTool(tool, target, reason string) error {
	if !a.interactive || a.editor == nil {
		return fmt.Errorf("%s requires per-operation authorization in full harness; no interactive approval UI is available", tool)
	}
	if a.busyBrowserPause != nil {
		a.editor.DiscardQueuedBusyInput()
		a.busyBrowserPause(true)
		defer a.busyBrowserPause(false)
	}
	prompt := a.tr("允许一次？[y] 允许 · [N/Enter/Esc] 取消", "Allow once? [y] allow · [N/Enter/Esc] cancel", "一度だけ許可？[y] 許可 · [N/Enter/Esc] キャンセル")
	allowed, err := a.editor.Confirm(a.fullApprovalLabel(tool, target, reason), prompt)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%s was not authorized", tool)
	}
	return nil
}

// fullApprovalLabel lays approval details out as checked lines above the action
// list: one for the approval heading, one naming the tool and its target.
func (a *app) fullApprovalLabel(tool, target, reason string) string {
	lines := []string{"✓ " + a.tr("完整工具权限审批", "Full harness approval", "Full harness の許可")}
	detail := "✓ " + tool
	if target = strings.TrimSpace(target); target != "" {
		detail += " · " + target
	}
	lines = append(lines, detail)
	if reason = strings.TrimSpace(reason); reason != "" {
		lines = append(lines, "  "+reason)
	}
	return strings.Join(lines, "\n")
}
