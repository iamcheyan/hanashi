package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

type testBackend struct{ requests []chat.Request }

func TestFullscreenHeaderIsMinimalAndAligned(t *testing.T) {
	a := &app{session: store.Session{Name: "Session title"}}
	line := a.headerBar(96)
	plain := strings.TrimRight(line, " ")
	if !strings.HasPrefix(plain, "✦ hoshi") || plain != "✦ hoshi" {
		t.Fatalf("header should contain only the aligned hoshi mark: %q", line)
	}
	if strings.Contains(line, "Session title") || strings.Contains(line, "Ctrl+C") || strings.Contains(line, "/") {
		t.Fatalf("header should not repeat startup details: %q", line)
	}
}

func TestClearKeepsSessionAndContext(t *testing.T) {
	var out bytes.Buffer
	h := store.Store{Root: t.TempDir(), Enabled: true}
	session := h.New("chat", "test.model")
	if err := h.SaveTurn(&session, store.Turn{User: "question", Assistant: "answer", Status: "complete"}, nil); err != nil {
		t.Fatal(err)
	}
	a := app{history: h, session: session, out: &out, lang: "en"}
	a.command("/clear")
	if a.session.ID != session.ID || a.session.ContextStart != 0 || len(a.session.Turns) != 1 {
		t.Fatalf("clear changed session: %+v", a.session)
	}
	if !strings.Contains(out.String(), "\x1b[2J\x1b[H") {
		t.Fatalf("screen not cleared: %q", out.String())
	}
}

func TestResponseSeparatesMutedStatusFromBody(t *testing.T) {
	for _, color := range []bool{true, false} {
		var out bytes.Buffer
		h := store.Store{}
		a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64}, history: h, session: h.New("fixture", "test.model"), backend: &testBackend{}, out: &out, lang: "en", color: color}
		a.showModel()
		a.dispatch([]terminal.Part{{Text: "hello"}})
		a.dispatch([]terminal.Part{{Text: "/show"}})
		str := out.String()
		for _, status := range []string{"Current model: test.model", "Estimated input:", "Request tokens:", "Output speed:", "#1 ·"} {
			prefix := ""
			if color {
				prefix = "\x1b[90m"
			}
			if !strings.Contains(str, prefix+status) {
				t.Errorf("color=%t: missing status %q in %q", color, status, str)
			}
		}
		if strings.Count(str, "offline reply\n") != 2 || !strings.Contains(str, "\nhello\n") || strings.Count(str, "✦") != 2 {
			t.Errorf("color=%t: model or user body was styled: %q", color, str)
		}
		if color && !strings.Contains(str, "\x1b[1;35m✦\x1b[0m offline reply\n\x1b[90mRequest tokens:") {
			t.Errorf("assistant marker was not reset before reply/status: %q", str)
		}
		if !color && strings.ContainsRune(str, '\x1b') {
			t.Errorf("unexpected escapes in plain output: %q", str)
		}
	}
}

func TestInterruptedPartialAnswerIsIncludedInNextRequestHistory(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	session := history.New("continue", "test.model")
	if err := history.SaveTurn(&session, store.Turn{Model: session.Model, User: "first", Assistant: "partial answer", Status: "interrupted"}, nil); err != nil {
		t.Fatal(err)
	}
	backend := &testBackend{}
	a := app{cfg: store.Settings{Model: session.Model, Thinking: chat.ThinkingOff}, history: history, session: session, backend: backend, out: io.Discard}
	a.dispatch([]terminal.Part{{Text: "continue"}})
	if len(backend.requests) != 1 || len(backend.requests[0].History) != 1 || backend.requests[0].History[0] != (chat.Pair{User: "first", Assistant: "partial answer"}) {
		t.Fatalf("interrupted answer missing from follow-up context: %+v", backend.requests)
	}
}

func (b *testBackend) Send(_ context.Context, req chat.Request, delta func(string)) chat.Result {
	b.requests = append(b.requests, req)
	delta("offline reply")
	return chat.Result{Text: "offline reply", StopReason: "end_turn", Usage: &chat.Usage{InputTokens: 5, OutputTokens: 3, TotalTokens: 8}}
}

func TestLocalModelCommandsAndMultimodalContext(t *testing.T) {
	var out bytes.Buffer
	backend := &testBackend{}
	h := store.Store{Root: t.TempDir(), Enabled: true}
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64}, history: h, prefs: h, session: h.New("fixture", "test.first"), backend: backend, out: &out, lang: "en"}
	a.dispatch([]terminal.Part{{Text: "/model"}})
	a.dispatch([]terminal.Part{{Text: "/model test.next"}})
	if len(backend.requests) != 0 || h.LastModel() != "test.next" || !strings.Contains(out.String(), "Current model: test.next") {
		t.Fatalf("model state not updated: %s", out.String())
	}
	image := chat.Image{Data: []byte("test"), Format: "png", Name: "sample.png", Width: 10, Height: 10}
	a.dispatch([]terminal.Part{{Text: "left "}, {Image: &image}, {Text: "right"}})
	a.dispatch([]terminal.Part{{Text: "follow-up"}})
	if len(backend.requests) != 2 {
		t.Fatalf("got %d requests", len(backend.requests))
	}
	first, second := backend.requests[0], backend.requests[1]
	if first.Text != "left right" || len(first.Images) != 1 || second.Model != "test.next" || len(second.Images) != 0 || len(second.History) != 1 || second.History[0].User != "left right" {
		t.Fatalf("unexpected payloads: %+v", backend.requests)
	}
	if !strings.Contains(out.String(), "10 / 6 / 16") {
		t.Fatalf("missing session usage: %s", out.String())
	}
}

func TestFoldedPastesExpandInPlaceAndAreNeverCommands(t *testing.T) {
	var out bytes.Buffer
	backend := &testBackend{}
	h := store.Store{}
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64}, history: h, session: h.New("fixture", "test.model"), backend: backend, out: &out, lang: "en"}
	paste := "first\n\t日本語\n"
	img := chat.Image{Data: []byte{1}, Format: "png", Name: "fixture.png", Width: 1, Height: 1}
	a.dispatch([]terminal.Part{{Text: "before "}, {Paste: &paste}, {Image: &img}, {Text: "after"}})
	want := "before " + paste + "after"
	if len(backend.requests) != 1 || backend.requests[0].Text != want || len(backend.requests[0].Images) != 1 || a.session.Turns[0].User != want {
		t.Fatalf("paste was not expanded at its original position: %+v", backend.requests)
	}
	command := "/exit\n"
	if !a.dispatch([]terminal.Part{{Paste: &command}}) || len(backend.requests) != 2 || backend.requests[1].Text != command {
		t.Fatal("pasted command text must be sent as a message, not executed")
	}
}

func TestThinkChoiceSurvivesRestartWithoutSending(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg, err := store.Load(store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	h := store.Store{Root: cfg.StateDir, Enabled: true}
	backend := &testBackend{}
	a := app{cfg: cfg, prefs: h, history: h, out: &out, backend: backend, lang: "en"}
	a.dispatch([]terminal.Part{{Text: "/think off"}})
	a.dispatch([]terminal.Part{{Text: "/think invalid"}})
	restarted, err := store.Load(store.Options{})
	if err != nil || restarted.Thinking != chat.ThinkingOff || len(backend.requests) != 0 {
		t.Fatalf("thinking did not persist locally: %v, %v", restarted.Thinking, err)
	}
}

func TestStartupChoicesAreRememberedAndPrivateModeDoesNotOverwrite(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	stream, save := false, true
	o := store.Options{Provider: "openai", Model: "fixture.model", Thinking: "off", MaxInput: 2048, MaxOutput: 512, ResponseTimeout: "10m", Stream: &stream, SaveImages: &save}
	cfg, err := store.Load(o)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	h := store.Store{Root: cfg.ConversationDir, Enabled: true}
	a := app{cfg: cfg, history: h, prefs: store.Store{Root: cfg.StateDir, Enabled: true}, session: h.New("test", cfg.Model), out: &out}
	a.rememberStartup(o)
	restarted, err := store.Load(store.Options{})
	if err != nil || restarted.Provider != "openai" || restarted.Thinking != "off" || restarted.MaxOutput != 512 || restarted.MaxInput != 2048 || restarted.ResponseTimeout != 10*time.Minute || restarted.Stream || !restarted.SaveImages {
		t.Fatalf("settings not restored: %+v, %v, %s", restarted, err, &out)
	}
	if got := (store.Store{Root: restarted.ConversationDir, Enabled: true}).LastModel(); got != "fixture.model" {
		t.Fatalf("model not remembered: %q (initial=%q endpoint=%q restarted=%q endpoint=%q model=%q output=%q)", got, cfg.ConversationDir, cfg.Endpoint, restarted.ConversationDir, restarted.Endpoint, restarted.Model, out.String())
	}
	private, err := store.Load(store.Options{NoHistory: true, Thinking: "on"})
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = private
	a.prefs.Enabled = false
	a.history.Enabled = false
	a.rememberStartup(store.Options{NoHistory: true, Thinking: "on"})
	restored, err := store.Load(store.Options{})
	if err != nil || restored.Thinking != "off" {
		t.Fatalf("private setting leaked: %s, %v", restored.Thinking, err)
	}
}

func TestThinkCommandControlsSubsequentRequests(t *testing.T) {
	var out bytes.Buffer
	backend := &testBackend{}
	h := store.Store{}
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64, Thinking: "auto"},
		history: h, session: h.New("fixture", "test.model"), backend: backend, out: &out, lang: "en"}
	for i, mode := range []chat.Thinking{chat.ThinkingOn, chat.ThinkingOff, chat.ThinkingAuto} {
		a.dispatch([]terminal.Part{{Text: "/think " + string(mode)}})
		a.dispatch([]terminal.Part{{Text: "/think invalid"}})
		if len(backend.requests) != i || !strings.Contains(out.String(), "Thinking mode: "+string(mode)) {
			t.Fatalf("command did not set %s locally: %s", mode, out.String())
		}
		a.dispatch([]terminal.Part{{Text: "hello"}})
		if len(backend.requests) != i+1 || backend.requests[i].Thinking != mode {
			t.Fatalf("request did not use %s: %+v", mode, backend.requests)
		}
	}
}

func TestVersionAndCurrentModelDoNotNeedTerminal(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, err bytes.Buffer
	if code := run([]string{"--version"}, nil, &out, &err); code != 0 || out.String() != "hoshi "+version+"\n" {
		t.Fatalf("version: %d, %s, %s", code, &out, &err)
	}
	out.Reset()
	if code := run([]string{"--current-model", "--provider", "openai", "--model", "test.model"}, nil, &out, &err); code != 0 || out.String() != "test.model\n" {
		t.Fatalf("model: %d, %s, %s", code, &out, &err)
	}
}

func TestOneShotInputModesAndLimits(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("from stdin"); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	got, err := readOneShot(file, "question", "-")
	if err != nil || got != "question\nfrom stdin" {
		t.Fatalf("combined input = %q, %v", got, err)
	}
	if _, err := readOneShot(file, "", "file.txt"); err == nil {
		t.Fatal("expected invalid stdin source to fail")
	}
}

func TestPromptModeRequiresConfiguredModelWithoutTerminal(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, stderr bytes.Buffer
	if code := run([]string{"--prompt", "hello", "--provider", "openai"}, nil, &out, &stderr); code != 1 || !strings.Contains(stderr.String(), "select a model") {
		t.Fatalf("prompt mode without a model: code=%d stderr=%s", code, &stderr)
	}
}

func TestSessionTitleUsesFirstLineAndLimit(t *testing.T) {
	if got := sessionTitle("  first  line  \nsecond line "); got != "first line" {
		t.Fatalf("title = %q", got)
	}
	if got := sessionTitle(strings.Repeat("界", 60)); utf8.RuneCountInString(got) != 48 || !strings.HasSuffix(got, "…") {
		t.Fatalf("title limit = %q", got)
	}
}

type failingBackend struct{}

func (failingBackend) Send(context.Context, chat.Request, func(string)) chat.Result {
	return chat.Result{Err: errors.New("request failed")}
}

func TestFailedRequestKeepsFullDraft(t *testing.T) {
	var out bytes.Buffer
	parts := []terminal.Part{{Text: "before"}, {Paste: ptrString("\nlarge\ntext")}, {Text: "after"}}
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64}, history: store.Store{}, session: store.Store{}.New("fixture", "test.model"), backend: failingBackend{}, out: &out, lang: "en"}
	a.dispatch(parts)
	if !a.requestFailed || len(a.draft) != len(parts) || a.draft[1].Paste == nil || *a.draft[1].Paste != "\nlarge\ntext" {
		t.Fatalf("failed request did not preserve complete draft: %+v", a.draft)
	}
}

func TestSuccessfulFirstTurnTitlesUntitledSession(t *testing.T) {
	var out bytes.Buffer
	h := store.Store{}
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64}, history: h, session: h.New("Untitled", "test.model"), backend: &testBackend{}, out: &out, lang: "en"}
	a.dispatch([]terminal.Part{{Text: "  First question  \nsecond line"}})
	if a.session.Name != "First question" {
		t.Fatalf("automatic title = %q", a.session.Name)
	}
	a.session.Name = "Manually named"
	a.dispatch([]terminal.Part{{Text: "another message"}})
	if a.session.Name != "Manually named" {
		t.Fatalf("manual title was overwritten: %q", a.session.Name)
	}
}

func TestOneShotPromptTreatsSlashPrefixAsMessage(t *testing.T) {
	var out bytes.Buffer
	backend := &testBackend{}
	h := store.Store{}
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 1024, MaxOutput: 64}, history: h, session: h.New("fixture", "test.model"), backend: backend, out: &out, lang: "en", literalInput: true}
	a.dispatch([]terminal.Part{{Text: "/help"}})
	if len(backend.requests) != 1 || backend.requests[0].Text != "/help" {
		t.Fatalf("slash-prefixed one-shot text was treated as a command: %+v", backend.requests)
	}
}

func ptrString(s string) *string { return &s }

func TestSessionInfoResumeNameAndNew(t *testing.T) {
	var out bytes.Buffer
	h := store.Store{Root: t.TempDir(), Enabled: true}
	saved := h.New("saved conversation", "test.saved")
	for i := 0; i < 7; i++ {
		if err := h.SaveTurn(&saved, store.Turn{User: "remember this", Assistant: "recorded answer", Timestamp: time.Unix(int64(i), 0).UTC().Format(time.RFC3339), Usage: &chat.Usage{InputTokens: 5, OutputTokens: 3, TotalTokens: 8}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	saved.ContextStart = 1
	if err := h.State(&saved); err != nil {
		t.Fatal(err)
	}
	backend := &testBackend{}
	a := app{cfg: store.Settings{Provider: "openai", MaxInput: 8192, MaxOutput: 64}, history: h, prefs: h, session: h.New("other", "test.other"), backend: backend, out: &out, lang: "en"}
	current := a.session.ID
	a.command("/session")
	if a.session.ID != current || !strings.Contains(out.String(), "Session Info") || len(backend.requests) != 0 {
		t.Fatalf("session info changed session or called model: %s", out.String())
	}
	out.Reset()
	a.draft = []terminal.Part{{Text: "stale draft"}}
	a.command("/resume " + saved.ID)
	if a.session.ID != saved.ID || a.session.Model != saved.Model || a.session.ContextStart != 1 || len(a.session.Turns) != len(saved.Turns) || len(a.draft) != 0 {
		t.Fatalf("incomplete restoration: %+v", a.session)
	}
	if strings.Count(out.String(), "recorded answer") != len(saved.Turns) {
		t.Fatalf("restoration omitted history: %s", out.String())
	}
	a.dispatch([]terminal.Part{{Text: "follow up"}})
	if len(backend.requests) != 1 || backend.requests[0].Model != "test.saved" || len(backend.requests[0].History) != len(saved.Turns)-1 {
		t.Fatalf("restored context/model not used: %+v", backend.requests)
	}
	a.command("/name New name")
	loaded, err := h.Load(saved.ID)
	if err != nil || loaded.Name != "New name" || a.session.Name != loaded.Name {
		t.Fatalf("rename failed: %+v %v", loaded, err)
	}
	a.command("/new")
	if a.session.ID == saved.ID || len(a.session.Turns) != 0 || a.session.ContextStart != 0 || a.session.Model != saved.Model {
		t.Fatalf("new session did not reset context: %+v", a.session)
	}
	loaded, err = h.Load(saved.ID)
	if err != nil || len(loaded.Turns) != len(saved.Turns)+1 {
		t.Fatalf("new damaged saved session: %+v %v", loaded, err)
	}
}
