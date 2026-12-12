package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/plugins"
)

func TestParseOllamaSearchResults(t *testing.T) {
	html := []byte(`<a href="/library/qwen2.5" class="group"><h2><span>qwen2.5</span></h2><p>Great &amp; capable <b>open</b> model</p></a><a href="https://evil.invalid/library/steal"><h2><span>steal</span></h2><p>bad</p></a><a href="/library/../escape"><h2><span>escape</span></h2><p>bad</p></a><a href="/library/qwen2.5"><h2><span>qwen2.5</span></h2><p>duplicate</p></a>`)
	got := parseOllamaSearchResults(html, 20)
	if len(got) != 1 || got[0].Model != "qwen2.5" || got[0].Summary != "Great & capable open model" {
		t.Fatalf("results = %+v", got)
	}
}

func TestSearchOllamaModelsRejectsDisabledPlugin(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if _, err := searchOllamaModels(context.Background(), "qwen"); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("expected disabled plugin error, got %v", err)
	}
}

func TestLiveOllamaSearch(t *testing.T) {
	if os.Getenv("HOSHI_LIVE_OLLAMA_SEARCH") == "" {
		t.Skip("set HOSHI_LIVE_OLLAMA_SEARCH=1 to query ollama.com")
	}
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", root)
	m := pluginManager()
	if err := m.InstallArchive(ollamaSearchPluginID, "v1.0.0", searchPluginArchive(t)); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnabled(ollamaSearchPluginID, true); err != nil {
		t.Fatal(err)
	}
	results, err := searchOllamaModels(context.Background(), "qwen")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("official Ollama search returned no results")
	}
	t.Logf("official search returned %d models; first result: %s (%s)", len(results), results[0].Model, results[0].Summary)
}

func TestLiveOllamaPullViaHoshiClient(t *testing.T) {
	if os.Getenv("HOSHI_LIVE_OLLAMA_PULL") == "" {
		t.Skip("set HOSHI_LIVE_OLLAMA_PULL=1 to pull tinyllama through Hoshi")
	}
	backend := chat.NewOpenAI("http://localhost:11434/v1/chat/completions", true)
	if !backend.LocalOllama() {
		t.Fatal("backend did not recognize local Ollama")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	var progressEvents int
	if err := backend.PullModel(ctx, "tinyllama:latest", func(chat.ModelPullProgress) { progressEvents++ }); err != nil {
		t.Fatal(err)
	}
	models, err := backend.ListModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range models {
		if model == "tinyllama:latest" {
			t.Logf("Hoshi Ollama client pull verified; progress events: %d", progressEvents)
			return
		}
	}
	t.Fatal("pulled model absent from Ollama model list")
}

func TestOllamaSearchPluginArchiveLifecycle(t *testing.T) {
	root := t.TempDir()
	m := plugins.NewManager(root)
	archive := searchPluginArchive(t)
	if err := m.InstallArchive(ollamaSearchPluginID, "v1.0.0", archive); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PackagePath(ollamaSearchPluginID); err == nil {
		t.Fatal("newly installed plugin should stay disabled")
	}
	if err := m.SetEnabled(ollamaSearchPluginID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PackagePath(ollamaSearchPluginID); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnabled(ollamaSearchPluginID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PackagePath(ollamaSearchPluginID); err == nil {
		t.Fatal("disabled plugin remained accessible")
	}
}

func searchPluginArchive(t *testing.T) []byte {
	t.Helper()
	data := []byte(`{"schema_version":1,"search_url":"https://ollama.com/search?q={query}","model_url":"https://ollama.com/library/{model}","max_results":20}`)
	digest := sha256.Sum256(data)
	manifest, err := json.Marshal(plugins.Manifest{SchemaVersion: 1, ID: ollamaSearchPluginID, Name: "Ollama Model Search", Version: "1.0.0", Kind: "assets", HostAPI: 1, Entry: "search.json", Files: []plugins.File{{Path: "search.json", Size: int64(len(data)), SHA256: fmt.Sprintf("%x", digest)}}})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string][]byte{plugins.ManifestName: manifest, "search.json": data} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
