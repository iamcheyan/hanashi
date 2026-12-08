package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
)

func TestDiscoverOllamaAlongsideCurrentProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"local:latest"},{"id":"local:latest"},{"id":"another:4b"}]}`))
	}))
	defer server.Close()
	var out bytes.Buffer
	a := app{cfg: store.Settings{Provider: "bedrock"}, backend: &testBackend{}, out: &out, lang: "en"}
	a.session.Model = "local:latest"
	choices, err := a.modelChoicesWithOllama(context.Background(), chat.NewOpenAI(server.URL+"/v1/chat/completions", true))
	if err != nil {
		t.Fatal(err)
	}
	if len(choices) != 3 || choices[0].endpoint != "" || choices[0].id != "local:latest" {
		t.Fatalf("choices=%+v", choices)
	}
	for _, c := range choices[1:] {
		if c.endpoint != "http://localhost:11434/v1/chat/completions" || !c.ready || c.label != "Ollama" {
			t.Fatalf("invalid discovered model: %+v", c)
		}
	}
	server.Close()
	choices, err = a.modelChoicesWithOllama(context.Background(), chat.NewOpenAI(server.URL+"/v1/chat/completions", true))
	if err != nil || len(choices) != 1 {
		t.Fatalf("unavailable discovery broke current provider: %+v %v", choices, err)
	}
}

func TestSelectDiscoveredOllamaChangesProviderAndHistory(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	a := app{cfg: store.Settings{Provider: "bedrock", StateDir: root, History: true, Stream: true, MaxInput: 4096}, prefs: store.Store{Root: root, Enabled: true}, out: &out, lang: "en"}
	a.session = a.prefs.New("original", "remote.model")
	originalID := a.session.ID
	if err := a.useOpenAIEndpoint("http://localhost:11434/v1/chat/completions", "local:latest"); err != nil {
		t.Fatal(err)
	}
	backend, ok := a.backend.(*chat.OpenAI)
	if !ok || !backend.LocalOllama() || a.cfg.Provider != "openai" || a.cfg.MaxInput != 4096 || a.session.Model != "local:latest" || a.session.ID == originalID || a.history.Root == root {
		t.Fatalf("incorrect provider switch: %+v", a.cfg)
	}
	prefs, err := a.prefs.RuntimePreferences()
	if err != nil || prefs.Provider != "openai" || prefs.Endpoint != a.cfg.Endpoint {
		t.Fatalf("preferences=%+v err=%v", prefs, err)
	}
	want := a.cfg.ConversationDir
	if err := a.useOpenAIEndpoint("invalid", "broken"); err == nil || a.cfg.ConversationDir != want || a.session.Model != "local:latest" {
		t.Fatal("invalid switch changed state")
	}
}

func TestDiscoveredProviderSelectionAndPersistence(t *testing.T) {
	for _, provider := range chat.AvailableProviders() {
		t.Setenv(provider.KeyEnv, "")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer discovery-test-key" {
			t.Error("wrong provider credential")
		}
		fmt.Fprint(w, `{"data":[{"id":"cloud-model"},{"id":"cloud-model"}]}`)
	}))
	defer server.Close()
	t.Setenv("OPENAI_API_KEY", "discovery-test-key")
	t.Setenv("OPENAI_BASE_URL", server.URL+"/v1")
	root := t.TempDir()
	var out bytes.Buffer
	a := app{cfg: store.Settings{Provider: "bedrock", StateDir: root, History: true, Stream: true}, prefs: store.Store{Root: root, Enabled: true}, out: &out, lang: "en", backend: &testBackend{}}
	choices := a.providerModelChoices(context.Background())
	if len(choices) != 1 || choices[0].id != "cloud-model" || choices[0].label != "OpenAI" {
		t.Fatalf("choices=%+v", choices)
	}
	if err := a.useOpenAIEndpoint(choices[0].endpoint, choices[0].id); err != nil {
		t.Fatal(err)
	}
	if a.session.Model != "cloud-model" || a.cfg.Endpoint != server.URL+"/v1/chat/completions" {
		t.Fatalf("wrong selection: %+v", a.cfg)
	}
	prefs, err := a.prefs.RuntimePreferences()
	if err != nil || prefs.Endpoint != a.cfg.Endpoint || prefs.Provider != "openai" {
		t.Fatalf("prefs=%+v err=%v", prefs, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(root + "/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "discovery-test-key") {
			t.Fatal("credential persisted")
		}
	}
	server.Close()
	choices = a.providerModelChoices(context.Background())
	if len(choices) != 0 {
		t.Fatal("current endpoint discovered twice")
	}
	a.cfg.Provider = "bedrock"
	choices = a.providerModelChoices(context.Background())
	if len(choices) != 1 || !strings.Contains(choices[0].label, "suggested ID") {
		t.Fatalf("missing fallback: %+v", choices)
	}
}
