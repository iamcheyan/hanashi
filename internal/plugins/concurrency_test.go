package plugins

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func TestConcurrentInstallerProcesses(t *testing.T) {
	if root := os.Getenv("HOSHI_PLUGIN_LOCK_TEST_ROOT"); root != "" {
		id := os.Getenv("HOSHI_PLUGIN_LOCK_TEST_ID")
		if err := NewManager(root).InstallArchive(id, "v1.2.3", fixture(t, id, nil)); err != nil {
			t.Fatal(err)
		}
		return
	}
	root := t.TempDir()
	var commands []*exec.Cmd
	for _, id := range []string{"vim-browser", "vim-browser", "xerj", "ollama-model-search"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestConcurrentInstallerProcesses$")
		cmd.Env = append(os.Environ(), "HOSHI_PLUGIN_LOCK_TEST_ROOT="+root, "HOSHI_PLUGIN_LOCK_TEST_ID="+id)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, cmd)
	}
	for _, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	items, err := NewManager(root).List()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Version != "v1.2.3" {
			t.Fatalf("lost registry entry across processes: %+v", item)
		}
	}
}

func TestManagersShareRegistryLock(t *testing.T) {
	root := t.TempDir()
	if NewManager(root).mutex() != NewManager(filepath.Join(root, ".")).mutex() {
		t.Fatal("same root must share its lock")
	}
	var wg sync.WaitGroup
	for _, id := range []string{"vim-browser", "vim-browser", "xerj", "ollama-model-search"} {
		data := fixture(t, id, nil)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := NewManager(root).InstallArchive(id, "v1.2.3", data); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	items, err := NewManager(root).List()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Version != "v1.2.3" {
			t.Fatalf("concurrent install lost registry entry: %+v", item)
		}
	}
}
