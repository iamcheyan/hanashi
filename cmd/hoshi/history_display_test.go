package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestHistoryPromptCollapsesAttachedFileContent(t *testing.T) {
	prompt := "please read this\n<file path=\"docs/long name.md\">\nprivate file contents\nwith multiple lines\n</file>\nthanks"
	want := "please read this\n[@long name.md]\nthanks"
	if got := historyPrompt(prompt); got != want {
		t.Fatalf("historyPrompt() = %q, want %q", got, want)
	}
}

func TestShowTurnsUsesCompactFileLabelAndKeepsStoredPrompt(t *testing.T) {
	user := "question\n<file path=\"README.md\">\nvery long file body\n</file>"
	var out bytes.Buffer
	a := app{session: store.Session{Turns: []store.Turn{{User: user, Assistant: "answer", Status: "complete"}}}, out: &out, lang: "en"}
	a.showTurns(0)
	if got := out.String(); !strings.Contains(got, "[@README.md]") || !strings.Contains(got, "✦ answer") || strings.Contains(got, "very long file body") {
		t.Fatalf("unexpected transcript output: %q", got)
	}
	if a.session.Turns[0].User != user {
		t.Fatal("displaying transcript changed the stored prompt")
	}
}

func TestBrowseTranscriptMarksAssistantReply(t *testing.T) {
	a := app{session: store.Session{Turns: []store.Turn{{User: "question", Assistant: "answer", Status: "complete"}}}, lang: "en"}
	if got := a.browseTranscript(80); !strings.Contains(got, "✦ answer") {
		t.Fatalf("reader transcript did not mark assistant reply: %q", got)
	}
}
