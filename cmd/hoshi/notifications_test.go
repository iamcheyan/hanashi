package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestTopNotificationsShowMultipleJobsAndClampWidths(t *testing.T) {
	m := newBackgroundManager()
	defer m.Close()
	started := make(chan struct{}, 2)
	for _, id := range []string{"plugin", "model"} {
		m.Start(id, id, func(ctx context.Context, report func(string, int64, int64)) (any, error) {
			report("download", 5, 10)
			started <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}, nil)
	}
	<-started
	<-started
	a := app{interactive: true, downloads: m, lang: "en"}
	lines := a.notificationLines(28)
	if len(lines) != 2 {
		t.Fatalf("notifications: %v", lines)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > 28 || !strings.Contains(line, "50%") {
			t.Errorf("bad notification: %q", line)
		}
	}
}

func TestCompletionNotificationDoesNotEnterChatAndExpires(t *testing.T) {
	var out bytes.Buffer
	a := app{interactive: true, out: &out, lang: "en", downloads: newBackgroundManager()}
	a.downloads.Start("install", "install", func(context.Context, func(string, int64, int64)) (any, error) { return nil, errors.New("offline") }, func(any, error) string { return "Install failed" })
	a.downloads.wait.Wait()
	if result := a.pollBackground(); result != "" {
		t.Fatalf("completion leaked into draft: %q", result)
	}
	if out.Len() != 0 {
		t.Fatalf("completion leaked into chat: %q", out.String())
	}
	lines := a.notificationLines(80)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "! ") {
		t.Fatalf("missing failure: %v", lines)
	}
	a.notifications[0].Expires = time.Now().Add(-time.Second)
	if got := a.notificationLines(80); len(got) != 0 {
		t.Fatalf("expired notification: %v", got)
	}
}
