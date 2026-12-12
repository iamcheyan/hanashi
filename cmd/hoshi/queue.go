package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func (a *app) enqueueMessage(parts []terminal.Part, followUp bool) {
	var text strings.Builder
	message := queuedMessage{FollowUp: followUp}
	for _, part := range parts {
		switch {
		case part.Image != nil:
			message.Images = append(message.Images, *part.Image)
		case part.Paste != nil:
			text.WriteString(*part.Paste)
		default:
			text.WriteString(part.Text)
		}
	}
	message.Text = strings.TrimSpace(text.String())
	if message.Text == "" && len(message.Images) == 0 {
		return
	}
	a.queueMu.Lock()
	a.queued = append(a.queued, message)
	a.queueMu.Unlock()
}

func (a *app) restoreQueuedParts() []terminal.Part {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	var parts []terminal.Part
	for _, followUp := range []bool{false, true} {
		for _, message := range a.queued {
			if message.FollowUp != followUp {
				continue
			}
			if len(parts) > 0 {
				parts = append(parts, terminal.Part{Text: "\n\n"})
			}
			if message.Text != "" {
				parts = append(parts, terminal.Part{Text: message.Text})
			}
			for _, image := range message.Images {
				parts = append(parts, terminal.Part{Image: &image})
			}
		}
	}
	a.queued = nil
	return parts
}

func (a *app) queuedMessages() []queuedMessage {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	return append([]queuedMessage(nil), a.queued...)
}

// takeQueuedPrompts mirrors Pi PendingMessageQueue.take, independently for each queue.
func (a *app) takeQueuedPrompts(followUp bool) []chat.Prompt {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	mode := a.cfg.SteeringMode
	if followUp {
		mode = a.cfg.FollowUpMode
	}
	var prompts []chat.Prompt
	remaining := a.queued[:0]
	for _, message := range a.queued {
		if message.FollowUp == followUp && (mode == "all" || len(prompts) == 0) {
			prompts = append(prompts, chat.Prompt{Text: message.Text, Images: message.Images})
		} else {
			remaining = append(remaining, message)
		}
	}
	clear(a.queued[len(remaining):])
	a.queued = remaining
	return prompts
}

func (a *app) queueCommand(args []string) {
	messages := a.queuedMessages()
	if len(args) == 0 {
		if len(messages) == 0 {
			a.line(a.tr("没有排队消息。", "No queued messages.", "キューにメッセージはありません。"))
			return
		}
		for i, message := range messages {
			mode := a.tr("插入", "steer", "割り込み")
			if message.FollowUp {
				mode = a.tr("后续", "follow-up", "フォローアップ")
			}
			a.line(formatQueueRow(i+1, mode, message.Text))
		}
		return
	}
	if args[0] == "clear" {
		a.queueMu.Lock()
		a.queued = nil
		a.queueMu.Unlock()
		if a.editor != nil {
			a.editor.PaintBottom()
		}
		a.line(a.tr("已清空排队消息。", "Cleared queued messages.", "キューを消去しました。"))
		return
	}
	if args[0] == "restore" {
		if len(messages) == 0 {
			a.line(a.tr("没有排队消息。", "No queued messages.", "キューにメッセージはありません。"))
			return
		}
		a.draft = a.restoreQueuedParts()
		if a.editor != nil {
			a.editor.PaintBottom()
		}
		a.line(a.tr("已将队列恢复到输入框，可编辑后重新发送。", "Restored queued messages to the editor for editing.", "キューを入力欄に戻しました。編集して再送信できます。"))
		return
	}
	if args[0] == "drop" && len(args) == 2 {
		var index int
		if _, err := fmt.Sscan(args[1], &index); err != nil || index < 1 {
			a.problem(errors.New("usage: /queue [drop N|clear]"))
			return
		}
		a.queueMu.Lock()
		if index > len(a.queued) {
			a.queueMu.Unlock()
			a.problem(errors.New("queued message not found"))
			return
		}
		a.queued = append(a.queued[:index-1], a.queued[index:]...)
		a.queueMu.Unlock()
		if a.editor != nil {
			a.editor.PaintBottom()
		}
		a.line(a.tr("已删除排队消息。", "Dropped queued message.", "キューのメッセージを削除しました。"))
		return
	}
	a.problem(errors.New("usage: /queue [restore|drop N|clear]"))
}

func formatQueueRow(index int, mode, text string) string {
	return fmt.Sprintf("%d. [%s] %s", index, mode, text)
}
