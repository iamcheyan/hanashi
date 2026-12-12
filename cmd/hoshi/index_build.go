package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
)

const (
	workspaceIndexJobID = "xerj-index"
	indexWatchInterval  = 120 * time.Millisecond
)

// errIndexBackground marks a build that keeps running after this turn stops
// waiting for it.
var errIndexBackground = errors.New("project index build continues in the background")

// xerjStatusText marks host-side XERJ work the same way tool result lines mark
// it: a magenta marker and name, with muted detail text.
func (a *app) xerjStatusText(text string) string {
	if !a.color {
		return "✶ XERJ · " + text
	}
	pal := theme.Current()
	return "\x1b[" + pal.ToolAccent + "m✶\x1b[0m \x1b[" + pal.ToolAccent + "mXERJ\x1b[0m\x1b[" + pal.Muted + "m · " + text + "\x1b[39m"
}

// xerjLine prints one host-side XERJ status line.
func (a *app) xerjLine(text string) {
	fmt.Fprintln(a.out, a.xerjStatusText(text))
}

// transientLine owns one rewritten terminal line and erases it on Clear.
type transientLine struct {
	mu      sync.Mutex
	out     io.Writer
	width   int
	visible bool
}

func (a *app) newTransientLine() *transientLine {
	width := 0
	if a.replySize != nil {
		width, _ = a.replySize()
	}
	return &transientLine{out: a.out, width: width}
}

func (t *transientLine) Set(text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.out == nil {
		return
	}
	if t.width > 1 {
		text = ansi.Truncate(text, t.width-1, "…")
	}
	fmt.Fprint(t.out, "\r\x1b[2K", text)
	t.visible = true
}

func (t *transientLine) Clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.out == nil || !t.visible {
		return
	}
	fmt.Fprint(t.out, "\r\x1b[2K")
	t.visible = false
}

// indexBuildProgress renders the live status line shown while the first project
// index is built.
func (a *app) indexBuildProgress(progress backgroundProgress, elapsed time.Duration) string {
	frame := spinnerFrames[int(elapsed/spinnerInterval)%len(spinnerFrames)]
	label := a.tr("正在创建项目索引", "creating the project index", "プロジェクト索引を作成中")
	if progress.Total <= 0 {
		return a.xerjStatusText(fmt.Sprintf("%s %s · %s", frame, label, elapsed.Round(time.Second)))
	}
	const barWidth = 16
	filled := min(barWidth, max(0, int(float64(progress.Done)/float64(progress.Total)*barWidth)))
	bar := strings.Repeat("━", filled) + strings.Repeat("─", barWidth-filled)
	detail := fmt.Sprintf("[%s] %3d%% · %d/%d · %s", bar, int(100*progress.Done/progress.Total), progress.Done, progress.Total, elapsed.Round(time.Second))
	return a.xerjStatusText(frame + " " + label + " " + detail)
}

// ensureWorkspaceIndex makes sure the project index exists. A missing index is
// built by a background job, so an interrupted turn does not discard the work,
// while this turn waits for it. decorate adds the magenta XERJ lines and the
// live progress bar.
func (a *app) ensureWorkspaceIndex(ctx context.Context, decorate bool) error {
	if !a.needsWorkspaceIndex() {
		return nil
	}
	if a.printErrors != nil {
		// One-shot runs have no status area; build inline and stay quiet.
		index, err := a.semanticIndex()
		if err != nil {
			return err
		}
		_, err = index.ensure(ctx)
		return err
	}
	if decorate {
		a.xerjLine(a.tr("首次检索需要先建立项目索引，正在创建；Ctrl+C 可让它留在后台继续。",
			"The first search needs a project index; building it now. Ctrl+C keeps it running in the background.",
			"初回検索にはプロジェクト索引が必要です。作成を開始します。Ctrl+C を押すとバックグラウンドで続行します。"))
	}
	if a.downloads == nil {
		a.downloads = newBackgroundManager()
	}
	a.downloads.StartItems(workspaceIndexJobID,
		a.tr("XERJ · 正在创建项目索引", "XERJ · creating the project index", "XERJ · プロジェクト索引を作成中"),
		func(jobCtx context.Context, report func(string, int64, int64)) (any, error) {
			index, err := a.semanticIndex()
			if err != nil {
				return nil, err
			}
			return index.ensureObserved(jobCtx, report)
		},
		func(_ any, err error) string {
			if err != nil {
				return a.tr("✶ XERJ · 项目索引创建失败：", "✶ XERJ · project index build failed: ", "✶ XERJ · プロジェクト索引の作成に失敗しました：") + err.Error()
			}
			return a.tr("✶ XERJ · 项目索引已创建，项目检索现在可用。", "✶ XERJ · the project index is ready; project search can be used now.", "✶ XERJ · プロジェクト索引を作成しました。プロジェクト検索を利用できます。")
		})
	line := a.newTransientLine()
	defer line.Clear()
	started := time.Now()
	ticker := time.NewTicker(indexWatchInterval)
	defer ticker.Stop()
	for {
		job, ok := a.downloads.Status(workspaceIndexJobID)
		if !ok {
			return errors.New(a.tr("项目索引创建未能启动", "the project index build could not start", "プロジェクト索引の作成を開始できませんでした"))
		}
		if job.Finished {
			if decorate {
				a.downloads.Consume(workspaceIndexJobID)
			}
			return job.Err
		}
		if decorate {
			line.Set(a.indexBuildProgress(job.Progress, time.Since(started)))
		}
		select {
		case <-ctx.Done():
			line.Clear()
			if decorate {
				a.xerjLine(a.tr("项目索引仍在后台创建，完成后即可直接检索。",
					"The project index is still being created in the background and will be ready for later questions.",
					"プロジェクト索引はバックグラウンドで作成中です。完了後はそのまま検索できます。"))
			}
			return errIndexBackground
		case <-ticker.C:
		}
	}
}
