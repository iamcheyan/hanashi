package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestEcoDisablesXerjWithoutClearingIt(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"xerj", "index", "unrelated"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "data"), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := &app{cfg: store.Settings{StateDir: root, Index: store.IndexSettings{Enabled: true}}, prefs: store.Store{Root: root, Enabled: true}}
	if err := a.saveXerjEnabled(true); err != nil {
		t.Fatal(err)
	}
	a.cfg.Eco = true
	a.disableXerjForEco()
	if !a.cfg.Index.Enabled {
		t.Fatal("Eco should not erase or permanently disable XERJ preferences")
	}
	prefs, err := a.prefs.RuntimePreferences()
	if err != nil || prefs.IndexEnabled == nil || !*prefs.IndexEnabled {
		t.Fatalf("Eco changed persisted XERJ settings: %+v, %v", prefs, err)
	}
	if _, err := os.Stat(filepath.Join(root, "index", "data")); err != nil {
		t.Fatalf("Eco unexpectedly cleared the semantic index: %v", err)
	}
}

func TestClearXerjRemovesManagedDataAndDisablesIndex(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"xerj", "index", "unrelated"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "data"), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := &app{cfg: store.Settings{StateDir: root}, prefs: store.Store{Root: root, Enabled: true}}
	if err := a.saveXerjEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := a.clearXerj(); err != nil {
		t.Fatal(err)
	}
	prefs, err := a.prefs.RuntimePreferences()
	if err != nil || a.cfg.Index.Enabled || prefs.IndexEnabled == nil || *prefs.IndexEnabled {
		t.Fatalf("expected the index to be off: %+v, %v", prefs, err)
	}
	for _, name := range []string{"xerj", "index"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Errorf("expected removal of %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "unrelated", "data")); err != nil {
		t.Fatal(err)
	}
}
