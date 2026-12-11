package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func testEmbeddingVector(text string) []float64 {
	lower := strings.ToLower(text)
	return []float64{
		float64(strings.Count(lower, "alpha")),
		float64(strings.Count(lower, "beta")),
		1,
	}
}

func TestSemanticIndexSearchIncremental(t *testing.T) {
	chdirTempWorkspace(t)
	if err := os.WriteFile("alpha.go", []byte("package demo\n\nfunc AlphaThing() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("beta.go", []byte("package demo\n\nfunc BetaThing() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	inputs := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		inputs += len(payload.Input)
		mu.Unlock()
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
	defer server.Close()

	var out bytes.Buffer
	backend := &toolCapableTestBackend{}
	a := &app{
		cfg: store.Settings{
			Provider:  "openai",
			MaxInput:  100000,
			MaxOutput: 1024,
			Tools:     true,
			Style:     "normal",
			StateDir:  t.TempDir(),
			Index: store.IndexSettings{
				Enabled:      true,
				Endpoint:     server.URL + "/v1/embeddings",
				Model:        "test-embed",
				TopK:         3,
				MaxChars:     6000,
				MaxFiles:     100,
				MaxFileBytes: 1 << 20,
			},
		},
		session: store.Session{ID: "0123456789abcdef0123456789abcdef", Model: "test"},
		backend: backend,
		out:     &out,
		lang:    "en",
	}

	a.dispatch([]terminal.Part{{Text: "hello"}})
	if len(backend.requests) != 1 || !requestHasTool(backend.requests[0], "semantic_search") {
		t.Fatalf("normal mode should expose semantic_search: %+v", backend.requests)
	}

	result, err := a.runSemanticSearch(context.Background(), `{"query":"alpha"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "alpha.go") || !strings.Contains(result, "Semantic matches") {
		t.Fatalf("unexpected search result: %q", result)
	}
	firstInputs := inputCount(&mu, &inputs)
	if firstInputs < 3 {
		t.Fatalf("expected file chunks plus query to be embedded, got %d inputs", firstInputs)
	}

	if _, err := a.runSemanticSearch(context.Background(), `{"query":"alpha again"}`); err != nil {
		t.Fatal(err)
	}
	if second := inputCount(&mu, &inputs); second != firstInputs+1 {
		t.Fatalf("unchanged index should embed only the query: %d -> %d", firstInputs, second)
	}

	if err := os.WriteFile("alpha.go", []byte("package demo\n\nfunc AlphaThing() {}\nfunc AlphaExtra() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.runSemanticSearch(context.Background(), `{"query":"alpha"}`); err != nil {
		t.Fatal(err)
	}
	if third := inputCount(&mu, &inputs); third <= firstInputs+1 {
		t.Fatalf("changed file was not re-embedded: %d -> %d", firstInputs+1, third)
	}
}

func TestAttachedFileContentsDoNotTriggerWorkspaceSearch(t *testing.T) {
	chdirTempWorkspace(t)
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Error("a file attachment alone must not trigger an embedding request")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	backend := &toolCapableTestBackend{}
	var out bytes.Buffer
	a := &app{
		cfg: store.Settings{
			Provider: "openai", Tools: true, Style: "normal", StateDir: t.TempDir(),
			Index: store.IndexSettings{Enabled: true, Endpoint: server.URL, Model: "test-embed", TopK: 3, MaxChars: 6000, MaxFiles: 100, MaxFileBytes: 1 << 20},
		},
		session: store.Session{ID: "0123456789abcdef0123456789abcdef", Model: "test"},
		backend: backend, out: &out, lang: "en",
	}
	file := &terminal.FilePart{Name: "compare.py", Text: "# source/path.go\nprint('hello')\n"}
	a.dispatch([]terminal.Part{{File: file}, {Text: " 这个文件代码"}})
	if len(backend.requests) != 1 || requests != 0 {
		t.Fatalf("requests=%d embedding requests=%d", len(backend.requests), requests)
	}
	if !strings.Contains(backend.requests[0].Text, file.Text) {
		t.Fatalf("attached code missing from request: %q", backend.requests[0].Text)
	}
	if strings.Contains(backend.requests[0].System, "<workspace_index>\n") {
		t.Fatal("an irrelevant index result was added to the attached-file request")
	}
	if !strings.Contains(backend.requests[0].System, "answer from them directly") {
		t.Fatal("model was not instructed to use the already attached file")
	}
}

func TestHostSearchesExistingIndex(t *testing.T) {
	chdirTempWorkspace(t)
	if err := os.WriteFile("alpha.go", []byte("package demo\n\nfunc AlphaThing() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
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
	defer server.Close()
	var out bytes.Buffer
	backend := &toolCapableTestBackend{}
	a := &app{
		cfg: store.Settings{
			Provider: "openai", Tools: true, Style: "normal", StateDir: t.TempDir(),
			Index: store.IndexSettings{Enabled: true, Endpoint: server.URL, Model: "test-embed", TopK: 3, MaxChars: 6000, MaxFiles: 100, MaxFileBytes: 1 << 20},
		},
		session: store.Session{ID: "0123456789abcdef0123456789abcdef", Model: "test"},
		backend: backend, out: &out, lang: "en",
	}
	a.dispatch([]terminal.Part{{Text: "请先用 XERJ 搜索 alpha 是怎样组装的"}})
	if len(backend.requests) != 1 || !strings.Contains(backend.requests[0].System, "<workspace_index>") || !strings.Contains(backend.requests[0].System, "alpha.go") {
		t.Fatalf("host did not search the existing index: %+v", backend.requests)
	}
	if !strings.Contains(out.String(), "XERJ") {
		t.Fatalf("user did not see an XERJ line:\n%s", out.String())
	}
	backend.requests = nil
	a.dispatch([]terminal.Part{{Text: "hello"}})
	if len(backend.requests) != 1 || strings.Contains(backend.requests[0].System, "<workspace_index>\n") {
		t.Fatalf("greeting should not search the index: %+v", backend.requests)
	}
}

func requestHasTool(req chat.Request, name string) bool {
	for _, tool := range req.Tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func inputCount(mu *sync.Mutex, value *int) int {
	mu.Lock()
	defer mu.Unlock()
	return *value
}
