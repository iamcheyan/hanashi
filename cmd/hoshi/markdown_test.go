package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
	"github.com/rivo/uniseg"
)

type replyBackend func(context.Context, chat.Request, func(string)) chat.Result

func (b replyBackend) Send(ctx context.Context, req chat.Request, emit func(string)) chat.Result {
	return b(ctx, req, emit)
}

func TestAssistantReplyFormattingAddsDisplayMarkerOnly(t *testing.T) {
	a := app{lang: "en"}
	const answer = "# Answer"
	if got := a.formatReply(answer); got != "✦ # Answer\n" {
		t.Fatalf("formatted answer = %q", got)
	}
	if got := a.formatReplyPreview(answer); got != "✦ # Answer\n" {
		t.Fatalf("formatted preview = %q", got)
	}
	if answer != "# Answer" {
		t.Fatal("display marker modified model text")
	}
}

func TestFullscreenPreviewKeepsMultipleRowsBeforeCompletion(t *testing.T) {
	var frames [][]string
	p := replyPreview{immediate: true, render: func(s string) string { return s },
		paint: func(rows []string) { frames = append(frames, append([]string(nil), rows...)) }}
	p.feed("first\nsecond\nthird")
	if len(frames) != 1 || strings.Join(frames[0], "\n") != "first\nsecond\nthird" {
		t.Fatalf("stream lost earlier rows: %q", frames)
	}
	p.last = time.Now().Add(-previewInterval)
	p.feed("\nfourth")
	if len(frames[1]) != 4 {
		t.Fatalf("stream did not grow: %q", frames[1])
	}
	p.clear()
	if len(frames[2]) != 0 || p.rows != 0 {
		t.Fatal("preview did not clear")
	}
}

func TestStreamRendersMarkdownWithoutRepeatingFullScreenClear(t *testing.T) {
	renderer := newReplyRenderer(80)
	var out bytes.Buffer
	h := store.Store{}
	const text = "## A short introduction.\n\n| Key | Value |\n| --- | --- |\n| One | `item` |\n\n- *emphasis*\n\n```go\nfmt.Println(42)\n```"
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64}, history: h,
		session: h.New("fixture", "test.model"), out: &out, lang: "en", color: true, markdown: renderer, replySize: func() (int, int) { return 80, 24 }}
	a.backend = replyBackend(func(_ context.Context, _ chat.Request, emit func(string)) chat.Result {
		emit(text)
		return chat.Result{Text: text, StopReason: "end_turn", Usage: &chat.Usage{OutputTokens: 10}}
	})
	a.dispatch([]terminal.Part{{Text: "hello"}})
	output := out.String()
	if strings.Contains(output, "✦ hoshi") || !strings.Contains(output, "tok/s") {
		t.Fatalf("unexpected assistant heading or missing usage summary: %q", output)
	}
	if !strings.Contains(output, clearPreview) || !strings.Contains(output, "```go") || strings.Contains(output, "| --- | --- |") || !strings.Contains(output, "│") {
		t.Fatal("expected a rendered table and code block in the final reply")
	}
	if a.session.Turns[0].Assistant != text {
		t.Fatal("expected one rendered copy and unmodified Markdown in history")
	}
}

func TestPreviewRowsWrapAndKeepLatestScreenful(t *testing.T) {
	rows := previewRows("discard this line\n中文👩‍💻\nlast", 8, 3)
	if got := strings.Join(rows, "\n"); got != "中文👩‍💻\nlast" {
		t.Fatalf("wrong visible rows: %q", got)
	}
	rows = previewRows("中文👩‍💻next", 7, 4)
	if len(rows) != 2 || rows[0] != "中文👩‍💻" || rows[1] != "next" || uniseg.StringWidth(rows[0]) != 6 {
		t.Fatalf("did not wrap on a grapheme boundary: %q", rows)
	}
}

func TestInteractivePreviewRepaintsOnlyTrailingRow(t *testing.T) {
	var out bytes.Buffer
	p := replyPreview{out: &out, immediate: true, size: func() (int, int) { return 40, 12 }, render: func(s string) string { return s }}
	p.feed("first paragraph\nsecond paragraph")
	if p.rows != 1 || !strings.Contains(out.String(), "second paragraph") || strings.Contains(out.String(), "first paragraph") || strings.Contains(out.String(), "\x1b[1A") {
		t.Fatalf("interactive preview should paint only the trailing row: rows=%d frame=%q", p.rows, out.String())
	}
	out.Reset()
	p.last = time.Now().Add(-previewInterval)
	p.feed("\nthird paragraph")
	if p.rows != 1 || !strings.Contains(out.String(), "third paragraph") || strings.Contains(out.String(), "first paragraph") || strings.Contains(out.String(), "second paragraph") || strings.Contains(out.String(), "\x1b[1A") {
		t.Fatalf("interactive preview repainted old rows: rows=%d frame=%q", p.rows, out.String())
	}
	p.clear()
	if p.rows != 0 {
		t.Fatal("preview did not clear")
	}
}

func TestInteractivePreviewResetsAfterToolWithoutRepaintingPreviousRows(t *testing.T) {
	var out bytes.Buffer
	p := replyPreview{out: &out, immediate: true, size: func() (int, int) { return 80, 24 }, render: func(s string) string { return s }}
	p.feed("first answer paragraph\nsecond answer paragraph")
	if p.rows != 1 || strings.Contains(out.String(), "first answer paragraph") {
		t.Fatalf("preview used multiple rows: rows=%d output=%q", p.rows, out.String())
	}
	p.reset() // Tool-call boundary clears the transient preview.
	out.Reset()
	p.feed("continued answer after tool result")
	if p.rows != 1 || strings.Contains(out.String(), "first answer paragraph") || strings.Contains(out.String(), "\x1b[1A") {
		t.Fatalf("preview did not reset at tool boundary: rows=%d output=%q", p.rows, out.String())
	}
	p.clear()
}

func TestPreviewMovesCursorBackWhenRenderedRowsShrink(t *testing.T) {
	var out bytes.Buffer
	p := replyPreview{out: &out, render: func(s string) string { return s }}
	p.last = time.Now().Add(-previewInterval)
	p.feed("one\ntwo\nthree")
	out.Reset()
	p.text.Reset()
	p.text.WriteString("one")
	p.last = time.Now().Add(-previewInterval)
	p.feed("!")
	if !strings.Contains(out.String(), "\x1b[2A") {
		t.Fatalf("did not restore cursor after rows shrank: %q", out.String())
	}
}

func TestMarkdownOutputAllowsOnlyStyleControls(t *testing.T) {
	got := safeMarkdownOutput("\x1b[1mbold\x1b[0m\x1b[2J\a\u009bH")
	if got != "\x1b[1mbold\x1b[0m[2JH" {
		t.Fatalf("unexpected terminal controls: %q", got)
	}
}

func TestWaitingSpinner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		p := replyPreview{out: &out}
		stop := p.showSpinner("Waiting")
		time.Sleep(2*spinnerInterval + time.Millisecond)
		stop()
		stop()
		if strings.Count(out.String(), "Waiting") != 2 || !strings.HasSuffix(out.String(), clearPreview) {
			t.Fatalf("spinner did not render and clear: %q", out.String())
		}
	})
}

func TestConversationTextSharesLeftMargin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		p := replyPreview{out: &out, color: true, immediate: true}
		stop := p.showSpinner("回答を生成中…")
		time.Sleep(610 * time.Millisecond)
		stop()
		if !strings.HasPrefix(out.String(), clearPreview+"\x1b[35m⠋") || !strings.Contains(out.String(), "回答を生成中… · 0.6s") {
			t.Fatalf("unexpected spinner: %q", out.String())
		}
		spinner := ansi.Strip(strings.Split(out.String(), clearPreview)[1])
		column := ansi.StringWidth(strings.TrimSuffix(spinner, "回答を生成中…"))
		renderer := newReplyRenderer(40)
		for _, reply := range []string{renderer.render("回答", 40, true), renderer.renderPreview("回答", 40, false)} {
			indent, _, _ := strings.Cut(ansi.Strip(reply), "回答")
			if ansi.StringWidth(indent) != column || column != ansi.StringWidth(terminal.PromptPrefix) {
				t.Fatalf("prompt, spinner and reply have different text columns: %q, %q", spinner, reply)
			}
		}
	})
}

func TestPreviewRepaintKeepsPhysicalRowsAndClearsToOrigin(t *testing.T) {
	var out bytes.Buffer
	p := replyPreview{out: &out, render: func(s string) string { return s }}
	p.feed("一行\ntwo\nthree")
	if !strings.HasPrefix(out.String(), "\x1b[?7l") || !strings.HasSuffix(out.String(), "\x1b[?7h") {
		t.Fatalf("preview must bracket repaint with wrapping disabled: %q", out.String())
	}
	out.Reset()
	p.text.Reset()
	p.last = time.Time{}
	p.feed(" ")
	if p.rows != 0 || strings.Count(out.String(), "\x1b[2A") != 2 || strings.Contains(out.String(), "\x1b[3A") {
		t.Fatalf("clearing the preview must return to its first row: %q", out.String())
	}
}

func TestInterruptDraftDependsOnVisibleAnswer(t *testing.T) {
	for _, markdown := range []bool{false, true} {
		for _, chunk := range []string{"", " \n", "Partial reply"} {
			var out bytes.Buffer
			h := store.Store{}
			a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024}, history: h, session: h.New("fixture", "test.model"), out: &out, lang: "en"}
			if markdown {
				a.markdown = newReplyRenderer(80)
				a.replySize = func() (int, int) { return 80, 24 }
			}
			a.backend = replyBackend(func(_ context.Context, _ chat.Request, emit func(string)) chat.Result {
				emit(chunk)
				return chat.Result{StopReason: "interrupted", Err: context.Canceled}
			})
			a.dispatch([]terminal.Part{{Text: "test prompt"}})
			shown := strings.TrimSpace(chunk) != ""
			if (len(a.draft) == 0) != shown || a.session.Turns[0].Status != "interrupted" {
				t.Fatalf("markdown=%t chunk=%q draft=%+v turns=%+v", markdown, chunk, a.draft, a.session.Turns)
			}
			if shown && (a.session.Turns[0].Assistant != chunk || !strings.Contains(ansi.Strip(out.String()), "✦") || !strings.Contains(out.String(), chunk)) {
				t.Fatalf("markdown=%t did not retain partial reply: %q", markdown, out.String())
			}
		}
	}
}
