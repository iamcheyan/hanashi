package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
)

// headerBar renders the full-screen top bar: a hoshi mark on the left and the
// session name on the right, painted with the theme chrome colors.
func (a *app) headerBar(width int) string {
	pal := theme.Current()
	if width < 4 {
		return ""
	}
	left := " ✦ hoshi " + version
	right := a.tr("Ctrl+C 中断 · / 命令 · 帮助", "Ctrl+C interrupt · / commands · help", "Ctrl+C 中断 · / コマンド · ヘルプ")
	if a.fullScreen != nil && a.fullScreen.Active() && a.session.Name != "" {
		right = a.session.Name + " · " + right
	}
	if branch := a.currentBranch(); branch != "" {
		right = branch + " · " + right
	}
	if strings.TrimSpace(right) == "" {
		right = a.tr("未命名", "Untitled", "無題")
	}
	leftWidth, rightWidth := barWidth(left), barWidth(right)
	if leftWidth+rightWidth+2 > width {
		right = cutBar(right, max(0, width-leftWidth-2))
		rightWidth = barWidth(right)
	}
	gap := max(1, width-leftWidth-rightWidth)
	line := left + strings.Repeat(" ", gap) + right
	if a.color {
		rest := strings.TrimPrefix(line, left)
		line = "\x1b[" + pal.Accent + "m" + left + "\x1b[0m\x1b[" + pal.Info + "m" + rest + "\x1b[0m"
		if pal.FooterFG == "" {
			line = "\x1b[" + pal.Accent + "m" + left + "\x1b[0m" + rest
		}
	}
	return line
}

// repaintFrame restores the full-screen surface: background, header, recorded
// transcript rows, composer and status bar.
func (a *app) repaintFrame() {
	if a.fullScreen == nil || !a.fullScreen.Active() || a.frameOut == nil {
		return
	}
	width, _ := a.replySize()
	if err := a.fullScreen.PaintBackground(); err != nil {
		return
	}
	a.editor.InvalidateFrame()
	a.fullScreen.DrawHeader(width)
	a.editor.PaintBottom()
	if a.chatWindow != nil {
		a.chatWindow.Paint(true)
		return
	}
	top, bottom := a.editor.BodyRegion()
	if top > 0 && bottom >= top {
		height := bottom - top + 1
		var rows []string
		if a.body != nil {
			rows = a.body.Rows(height)
		}
		var frame strings.Builder
		fmt.Fprintf(&frame, "\x1b[%d;1H", top)
		blank := height - len(rows)
		for i := 0; i < height; i++ {
			frame.WriteString("\x1b[2K")
			if i >= blank {
				frame.WriteString(rows[i-blank])
			}
			if i+1 < height {
				frame.WriteString("\r\n")
			}
		}
		_, _ = fmt.Fprint(a.frameOut, frame.String())
	}
	if a.bodyOut != nil {
		a.bodyOut.Resync()
	}
}

// paintReplyPreview composes transient Markdown over the recorded body without
// sending cursor controls through the history buffer or moving the command bar.
func (a *app) paintReplyPreview(preview []string) {
	if a.chatWindow != nil {
		a.chatWindow.SetLive(preview)
		return
	}
	top, bottom := a.editor.BodyRegion()
	if a.frameOut == nil || top < 1 || bottom < top {
		return
	}
	width, _ := a.replySize()
	height := bottom - top + 1
	preview = preview[max(0, len(preview)-height):]
	var rows []string
	if a.body != nil {
		rows = append(rows, a.body.Rows(height-len(preview))...)
	}
	rows = append(rows, preview...)
	var frame strings.Builder
	frame.WriteString("\x1b7\x1b[?25l")
	blank := height - len(rows)
	for i := 0; i < height; i++ {
		fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[0m\x1b[2K", top+i)
		if i >= blank {
			frame.WriteString(ansi.Truncate(rows[i-blank], width-1, ""))
		}
	}
	frame.WriteString("\x1b[0m\x1b8")
	fmt.Fprint(a.frameOut, frame.String())
	if a.bodyOut != nil {
		a.bodyOut.Resync()
	}
}

// syncFrame keeps the header and status bar aligned when the terminal resizes.
func (a *app) syncFrame() {
	if a.fullScreen == nil || !a.fullScreen.Active() || a.replySize == nil {
		return
	}
	width, height := a.replySize()
	if a.lastFrame == [2]int{width, height} {
		return
	}
	a.lastFrame = [2]int{width, height}
	a.repaintFrame()
}

// barWidth measures a header label in terminal cells, ignoring escape codes.
func barWidth(s string) int { return ansi.StringWidth(s) }

// cutBar shortens a header label to a cell budget.
func cutBar(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(s, width, "…")
}
