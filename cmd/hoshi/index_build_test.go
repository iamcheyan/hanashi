package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func indexBuildEmbedServer(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		var payload struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		}
		data := make([]item, len(payload.Input))
		for i, text := range payload.Input {
			data[i] = item{Index: i, Embedding: testEmbeddingVector(text)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
}

func indexBuildApp(t *testing.T, endpoint string, out *bytes.Buffer) *app {
	t.Helper()
	return &app{
		cfg: store.Settings{
			Provider: "openai", Tools: true, Style: "normal", StateDir: t.TempDir(),
			Index: store.IndexSettings{
				Enabled: true, Endpoint: endpoint, Model: "test-embed",
				TopK: 3, MaxChars: 6000, MaxFiles: 100, MaxFileBytes: 1 << 20,
			},
		},
		session: store.Session{ID: "0123456789abcdef0123456789abcdef", Name: "index build", Model: "test"},
		backend: &toolCapableTestBackend{}, out: out, lang: "en", color: true,
	}
}

func TestHostBuildsMissingIndexThenSearches(t *testing.T) {
	chdirTempWorkspace(t)
	if err := os.WriteFile("alpha.go", []byte("package demo\n\nfunc AlphaThing() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server := indexBuildEmbedServer(t, 40*time.Millisecond)
	defer server.Close()
	var out bytes.Buffer
	a := indexBuildApp(t, server.URL, &out)
	backend := a.backend.(*toolCapableTestBackend)

	a.dispatch([]terminal.Part{{Text: "where is alpha implemented"}})
	if len(backend.requests) != 1 {
		t.Fatalf("requests = %d", len(backend.requests))
	}
	if !strings.Contains(backend.requests[0].System, "<workspace_index>") || !strings.Contains(backend.requests[0].System, "alpha.go") {
		t.Fatalf("first turn did not search the new index: %+v", backend.requests[0].System)
	}
	if a.needsWorkspaceIndex() {
		t.Fatal("index file was not created")
	}
	output := out.String()
	for _, want := range []string{
		"\x1b[35m✶\x1b[0m \x1b[35mXERJ\x1b[0m",
		"The first search needs a project index",
		"created the project index and searched it",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in:\n%s", want, output)
		}
	}

	out.Reset()
	a.dispatch([]terminal.Part{{Text: "where is alpha implemented"}})
	if strings.Contains(out.String(), "The first search needs a project index") {
		t.Fatalf("existing index was rebuilt:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "searched the project index") {
		t.Fatalf("missing search line:\n%s", out.String())
	}
}

func TestIndexBuildKeepsRunningAfterTurnStopsWaiting(t *testing.T) {
	chdirTempWorkspace(t)
	if err := os.WriteFile("alpha.go", []byte("package demo\n\nfunc AlphaThing() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server := indexBuildEmbedServer(t, 150*time.Millisecond)
	defer server.Close()
	var out bytes.Buffer
	a := indexBuildApp(t, server.URL, &out)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var err error
	func() {
		defer func() { _ = recover() }()
		err = a.ensureWorkspaceIndex(ctx, true)
	}()
	if err == nil || !strings.Contains(err.Error(), "background") {
		t.Fatalf("waiting should stop with a background note, got %v", err)
	}
	if !a.needsWorkspaceIndex() {
		t.Fatal("the build stopped with the turn")
	}
	deadline := time.Now().Add(10 * time.Second)
	for a.needsWorkspaceIndex() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if a.needsWorkspaceIndex() {
		t.Fatal("background build never finished")
	}
	if a.downloads != nil {
		if job, ok := a.downloads.Status(workspaceIndexJobID); !ok || !job.Finished || job.Err != nil {
			t.Fatalf("background job = %+v, %v", job, ok)
		}
		a.downloads.Close()
	}
}

func TestIndexBuildProgressLineAndFooterStatus(t *testing.T) {
	a := &app{color: true, lang: "en"}
	line := a.indexBuildProgress(backgroundProgress{Label: "build", Done: 5, Total: 10}, 3*time.Second)
	for _, want := range []string{"✶", "XERJ", "creating the project index", "50%", "5/10", "3s", "━"} {
		if !strings.Contains(line, want) {
			t.Fatalf("progress line %q is missing %q", line, want)
		}
	}
	plain := (&app{lang: "en"}).indexBuildProgress(backgroundProgress{Done: 0, Total: 0}, time.Second)
	if strings.Contains(plain, "\x1b[") || !strings.HasPrefix(plain, "✶ XERJ · ") {
		t.Fatalf("plain progress line = %q", plain)
	}

	manager := newBackgroundManager()
	if !manager.StartItems("xerj-index", "XERJ · creating the project index", func(ctx context.Context, report func(string, int64, int64)) (any, error) {
		report("XERJ · creating the project index", 3, 8)
		return nil, nil
	}, nil) {
		t.Fatal("item job did not start")
	}
	deadline := time.Now().Add(time.Second)
	for {
		jobs := manager.Active()
		if len(jobs) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("item job did not finish")
		}
		if status := a.backgroundStatus(80); status != "" && !strings.HasPrefix(status, "✶ ") {
			t.Fatalf("status = %q", status)
		}
		time.Sleep(5 * time.Millisecond)
	}
	manager.Close()
	if status := a.backgroundStatus(80); status != "" {
		t.Fatalf("finished job still shown: %q", status)
	}
}
