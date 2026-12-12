package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
)

type taskNotification struct {
	Text    string
	Failed  bool
	Expires time.Time
}

func (a *app) notifyTask(text string, err error) {
	if text == "" {
		return
	}
	if !a.interactive {
		a.line(text)
		return
	}
	a.notifications = append(a.notifications, taskNotification{Text: oneLine(ansi.Strip(text)), Failed: err != nil && !errors.Is(err, context.Canceled), Expires: time.Now().Add(12 * time.Second)})
	if len(a.notifications) > 20 {
		a.notifications = a.notifications[len(a.notifications)-20:]
	}
}

// notificationLines is read only on the terminal/UI thread; workers only update
// the background manager. Never render escape sequences from a worker goroutine.
func (a *app) notificationLines(width int) []string {
	now := time.Now()
	kept := a.notifications[:0]
	for _, n := range a.notifications {
		if now.Before(n.Expires) {
			kept = append(kept, n)
		}
	}
	a.notifications = kept
	var lines []string
	if a.downloads != nil {
		for _, job := range a.downloads.Active() {
			label := job.Label
			if job.Progress.Label != "" && job.Progress.Label != label {
				label += " · " + job.Progress.Label
			}
			job.Progress.Label = label
			lines = append(lines, backgroundJobStatus(job))
		}
	}
	for i := len(kept) - 1; i >= 0; i-- {
		prefix := "✓ "
		if kept[i].Failed {
			prefix = "! "
		}
		lines = append(lines, prefix+kept[i].Text)
	}
	if len(lines) > 3 {
		extra := len(lines) - 2
		lines = append(lines[:2], fmt.Sprintf(a.tr("还有 %d 条通知", "%d more notifications", "他 %d 件の通知"), extra))
	}
	for i, line := range lines {
		line = ansi.Truncate(oneLine(ansi.Strip(line)), max(0, width-1), "…")
		if a.color {
			line = "\x1b[" + theme.Current().Info + "m" + line + "\x1b[0m"
		}
		lines[i] = line
	}
	return lines
}
