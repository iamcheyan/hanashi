package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestPluginsListDoesNotInstallOrCreateState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", root)
	var out, stderr bytes.Buffer
	if code := run([]string{"plugins", "list"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("code %d: %s", code, stderr.String())
	}
	for _, id := range []string{"vim-browser", "xerj", "ollama-model-search"} {
		if !strings.Contains(out.String(), id) {
			t.Errorf("missing %s", id)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "hoshi", "plugins")); !os.IsNotExist(err) {
		t.Fatalf("listing created state: %v", err)
	}
}

func TestMissingPluginsOverrideLegacyFeaturePreferences(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := store.Settings{WebEnabled: true, VimMode: true}
	cfg.Index.Enabled = true
	applyPluginAvailability(&cfg)
	// Web chat ships with the binary, so it is not gated by plugin presence.
	if !cfg.WebEnabled || cfg.VimMode || cfg.Index.Enabled {
		t.Fatalf("plugin gating is wrong: %+v", cfg)
	}
	cfg.Index.Enabled = true
	cfg.Index.Endpoint = "https://example.com/embeddings"
	applyPluginAvailability(&cfg)
	if !cfg.Index.Enabled {
		t.Fatal("external embeddings should not require the local engine")
	}
}
