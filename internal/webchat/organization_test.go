package webchat

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestOrganizationSnapshotsAndConcurrentUpdates(t *testing.T) {
	s := &Server{History: store.Store{Root: t.TempDir(), Enabled: true}}
	if err := s.updateOrganization(func(o *sessionOrganization) { o.Pinned["one"] = true; o.Groups = []string{"work"} }); err != nil {
		t.Fatal(err)
	}
	snapshot := s.loadOrganization()
	snapshot.Pinned["one"] = false
	snapshot.Groups[0] = "changed"
	if got := s.loadOrganization(); !got.Pinned["one"] || got.Groups[0] != "work" {
		t.Fatalf("snapshot aliases live state: %+v", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				snapshot := s.loadOrganization()
				_ = snapshot.Pinned["one"]
				if err := s.updateOrganization(func(o *sessionOrganization) { o.Folders["one"] = "work" }); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	reloaded := (&Server{History: s.History}).loadOrganization()
	if !reloaded.Pinned["one"] || reloaded.Folders["one"] != "work" {
		t.Fatalf("organization did not persist: %+v", reloaded)
	}
}

func TestOrganizationFailedSaveDoesNotCommit(t *testing.T) {
	root := t.TempDir()
	s := &Server{History: store.Store{Root: root, Enabled: true}}
	_ = s.loadOrganization()
	if err := os.Mkdir(filepath.Join(root, "webchat-organization.json"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.updateOrganization(func(o *sessionOrganization) { o.Pinned["one"] = true }); err == nil {
		t.Fatal("expected persistence error")
	}
	if s.loadOrganization().Pinned["one"] {
		t.Fatal("failed save changed live state")
	}
}
