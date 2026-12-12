package main

import (
	"fmt"
	"strings"
)

func (a *app) queueSummary() string {
	messages := a.queuedMessages()
	if len(messages) == 0 {
		return ""
	}
	var rows []string
	for i, message := range messages {
		mode := a.tr("插入", "steer", "割り込み")
		if message.FollowUp {
			mode = a.tr("后续", "follow-up", "フォローアップ")
		}
		rows = append(rows, fmt.Sprintf("%d [%s] %s", i+1, mode, strings.TrimSpace(message.Text)))
	}
	return strings.Join(rows, "\n")
}
