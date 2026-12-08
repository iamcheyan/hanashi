package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func (a *app) footerLines(width int) []string {
	return terminal.RenderFooter(a.footerView(), width)
}

func (a *app) footerView() terminal.Footer {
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
	view := terminal.Footer{
		Path:          oneLine(path),
		Provider:      oneLine(a.cfg.Provider),
		Model:         oneLine(a.effectiveModel()),
		Thinking:      oneLine(string(a.cfg.Thinking)),
		ContextWindow: a.cfg.MaxInput,
		Auto:          a.cfg.MaxInput > 0,
		Color:         a.color,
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
	if a.cfg.MaxInput > 0 {
		tokens := 0
		if last != nil {
			tokens = last.ContextTokens()
		}
		percent := float64(tokens) / float64(a.cfg.MaxInput) * 100
		view.ContextPercent = &percent
	}
	return view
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
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" || branch == "HEAD" {
		return ""
	}
	return oneLine(branch)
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
