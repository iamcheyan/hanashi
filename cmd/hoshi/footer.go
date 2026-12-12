package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/pimsg"
	pisession "github.com/iamcheyan/hoshi/internal/session"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func (a *app) footerLines(width int) []string {
	line := terminal.RenderStatusBar(a.footerView(), width)
	if line == "" {
		return nil
	}
	return []string{line}
}

func (a *app) headerLine(width int) string {
	return terminal.RenderHeader("✦ hoshi", a.workspaceLabel(), width, a.color)
}

func (a *app) workspaceLabel() string {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	home, _ := os.UserHomeDir()
	path := formatCwd(cwd, home)
	if branch := a.currentBranch(); branch != "" {
		path += " (" + branch + ")"
	}
	if name := strings.TrimSpace(a.session.Name); name != "" {
		path += " • " + name
	}
	return oneLine(path)
}

func (a *app) modelContextWindow() int {
	return configuredContextWindow(a.cfg, a.effectiveModel())
}

func configuredContextWindow(cfg store.Settings, id string) int {
	window := cfg.ModelInfo(id).ContextWindow
	if window == 0 && cfg.Provider == "bedrock" {
		if model, ok := chat.BedrockPrice(id); ok {
			return model.Context
		}
	}
	return window
}

func (a *app) footerView() terminal.Footer {
	window := a.modelContextWindow()
	thinking := oneLine(string(a.cfg.Thinking))
	if a.cfg.Style == "chat-only" {
		thinking = ""
	}
	statusRight := ""
	if a.chatWindow != nil {
		statusRight = a.chatWindow.BrowseStatus()
	}
	if statusRight == "" {
		if n := len(a.queuedMessages()); n > 0 {
			statusRight = fmt.Sprintf(a.tr("队列 %d", "queued %d", "キュー %d"), n)
		}
	}
	view := terminal.Footer{
		Path:          a.workspaceLabel(),
		Provider:      oneLine(a.cfg.Provider),
		Model:         oneLine(a.effectiveModel()),
		Thinking:      thinking,
		ContextWindow: window,
		Color:         a.color,
		ToolsOff:      !a.toolsEnabled(),
		Style:         a.cfg.Style,
		StatusRight:   statusRight,
	}
	if view.Thinking == "" {
		view.Thinking = string(chat.ThinkingAuto)
	}
	var last *chat.Usage
	var cost float64
	priced := false
	for _, turn := range a.session.Turns {
		u := turn.Usage
		if u == nil {
			continue
		}
		view.Input += u.UncachedInput()
		view.Output += max(0, u.OutputTokens)
		view.CacheRead += max(0, u.CacheReadTokens)
		view.CacheWrite += max(0, u.CacheWriteTokens)
		last = u
		if c, ok := a.cost(turn.Model, u); ok {
			cost += c
			priced = true
		}
	}
	if priced {
		view.Cost = &cost
	}
	if last != nil && (last.CacheReadTokens > 0 || last.CacheWriteTokens > 0) {
		denom := last.UncachedInput() + max(0, last.CacheReadTokens) + max(0, last.CacheWriteTokens)
		if denom > 0 {
			hit := float64(max(0, last.CacheReadTokens)) / float64(denom) * 100
			view.CacheHit = &hit
		}
	}
	// Context usage follows Pi's getContextUsage semantics: projected tokens from
	// the current context window, not cumulative session usage. After compaction,
	// if no assistant response with usage exists yet, the percentage is unknown.
	if window > 0 && a.session.Pi != nil {
		tokens := a.piProjectedContextTokens()
		if tokens >= 0 {
			percent := float64(tokens) / float64(window) * 100
			view.ContextPercent = &percent
		}
	}
	return view
}

// piProjectedContextTokens returns the projected token count for the active
// session, or -1 if unknown (e.g. after compaction with no new usage).
func (a *app) piProjectedContextTokens() int {
	if a.session.Pi == nil {
		return -1
	}
	// Check if there's a compaction entry after the last assistant usage.
	// If so, the usage is stale and we don't have a reliable count yet.
	branch := a.session.Pi.ActiveBranch()
	projected := a.session.Pi.Project()
	if !hasPostCompactionUsage(branch, projected) {
		return -1
	}
	return store.PiProjectedTokens(projected, branch)
}

// hasPostCompactionUsage checks whether any assistant message in the projection
// has usage data after the latest compaction entry.
func hasPostCompactionUsage(branch []pisession.Entry, projected pisession.Projection) bool {
	// Find the latest compaction entry index.
	compactionIdx := -1
	for i := len(branch) - 1; i >= 0; i-- {
		if branch[i].Type == pisession.TypeCompaction {
			compactionIdx = i
			break
		}
	}
	if compactionIdx < 0 {
		// No compaction yet; any assistant usage is valid.
		return true
	}
	// Check if any projected entry after the compaction has assistant usage.
	compactionID := branch[compactionIdx].ID
	found := false
	for i := len(projected.Entries) - 1; i >= 0; i-- {
		entry := projected.Entries[i]
		if entry.Entry.ID == compactionID {
			break
		}
		for _, msg := range entry.Messages {
			if msg.Role == pimsg.RoleAssistant && msg.Usage != nil &&
				msg.StopReason != pimsg.StopError && msg.StopReason != pimsg.StopAborted {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	return found
}

func (a *app) currentBranch() string {
	if !a.branchAt.IsZero() && time.Since(a.branchAt) < 3*time.Second {
		return a.branch
	}
	a.branch = gitBranch()
	a.branchAt = time.Now()
	return a.branch
}

func gitBranch() string {
	dir, err := os.Getwd()
	if err != nil || dir == "" {
		return ""
	}
	return gitBranchFromDir(dir)
}

func gitBranchFromDir(start string) string {
	dir := start
	for {
		gitPath := filepath.Join(dir, ".git")
		info, err := os.Stat(gitPath)
		if err == nil {
			var headPath string
			if info.IsDir() {
				headPath = filepath.Join(gitPath, "HEAD")
			} else if raw, err := os.ReadFile(gitPath); err == nil {
				line := strings.TrimSpace(string(raw))
				if target, ok := strings.CutPrefix(line, "gitdir:"); ok {
					target = strings.TrimSpace(target)
					if !filepath.IsAbs(target) {
						target = filepath.Join(dir, target)
					}
					headPath = filepath.Join(target, "HEAD")
				}
			}
			if headPath != "" {
				if raw, err := os.ReadFile(headPath); err == nil {
					head := strings.TrimSpace(string(raw))
					if ref, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
						return oneLine(strings.TrimSpace(ref))
					}
				}
			}
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func formatCwd(cwd, home string) string {
	if cwd == "" {
		return ""
	}
	if home == "" {
		return cwd
	}
	absCwd, err1 := filepath.Abs(cwd)
	absHome, err2 := filepath.Abs(home)
	if err1 != nil || err2 != nil {
		return cwd
	}
	rel, err := filepath.Rel(absHome, absCwd)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return cwd
	}
	if rel == "." {
		return "~"
	}
	return "~" + string(os.PathSeparator) + rel
}

func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		default:
			return r
		}
	}, s)
}
