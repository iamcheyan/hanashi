package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fixture(t *testing.T, id string, extra map[string][]byte) []byte {
	t.Helper()
	payload := []byte("hello")
	hash := sha256.Sum256(payload)
	m := Manifest{SchemaVersion: 1, ID: id, Name: "Sample", Version: "v1.2.3", Kind: "assets", HostAPI: 1, Files: []File{{Path: "page.html", Size: int64(len(payload)), SHA256: fmt.Sprintf("%x", hash)}}}
	if id == "xerj" {
		m.Kind = "executable"
		m.Entry = "page.html"
		m.Platforms = []string{runtime.GOOS + "/" + runtime.GOARCH}
	}
	mb, _ := json.Marshal(m)
	b := new(bytes.Buffer)
	z := zip.NewWriter(b)
	files := map[string][]byte{ManifestName: mb, "page.html": payload}
	for k, v := range extra {
		files[k] = v
	}
	for name, data := range files {
		w, e := z.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write(data); e != nil {
			t.Fatal(e)
		}
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func TestOfflineLifecycle(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	m := NewManager(root)
	m.Client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected network"); return nil, nil })}
	list, err := m.List()
	if err != nil || len(list) != len(Catalog()) {
		t.Fatalf("list: %v %v", list, err)
	}
	if _, err = os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("list created root")
	}
	data := fixture(t, "xerj", nil)
	if err = m.InstallArchive("xerj", "v1.2.3", data); err != nil {
		t.Fatal(err)
	}
	if err = m.InstallArchive("xerj", "v1.2.3", data); err != nil {
		t.Fatal("reinstall must be idempotent:", err)
	}
	if _, err = m.ResolveEntry("xerj"); err == nil {
		t.Fatal("disabled entry resolved")
	}
	if err = m.SetEnabled("xerj", true); err != nil {
		t.Fatal(err)
	}
	entry, err := m.ResolveEntry("xerj")
	if err != nil || !strings.HasSuffix(entry, "page.html") {
		t.Fatalf("entry %q: %v", entry, err)
	}
	if err = m.SetEnabled("xerj", false); err != nil {
		t.Fatal(err)
	}
	if _, err = m.PackagePath("xerj"); err == nil {
		t.Fatal("disabled path")
	}
	if err = m.Remove("xerj"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, "packages", "xerj")); !os.IsNotExist(err) {
		t.Fatal("package remains")
	}
}
func TestRejectArchivesAndPreserveInstall(t *testing.T) {
	m := NewManager(t.TempDir())
	good := fixture(t, "vim-browser", nil)
	if err := m.InstallArchive("vim-browser", "v1.2.3", good); err != nil {
		t.Fatal(err)
	}
	for name, extra := range map[string]map[string][]byte{"escape": {"../escape": {}}, "colon": {"C:evil": {}}, "undeclared": {"extra": {}}, "conflict": {"page.html/child": {}}, "checksum": {"page.html": []byte("wrong")}} {
		t.Run(name, func(t *testing.T) {
			if err := m.InstallArchive("vim-browser", "v1.2.4", fixture(t, "vim-browser", extra)); err == nil {
				t.Fatal("accepted invalid archive")
			}
			items, _ := m.List()
			if items[0].Version != "v1.2.3" {
				t.Fatal("failed install changed registry")
			}
		})
	}
	if err := m.InstallArchive("vim-browser", "v1.2.4", []byte("not zip")); err == nil {
		t.Fatal("accepted non-ZIP")
	}
	for _, bad := range []string{"page.html", "PAGE.HTML", "page.html/child"} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for _, name := range []string{"manifest.json", "page.html", bad} {
			w, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = w.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := m.InstallArchive("vim-browser", "v1.2.4", b.Bytes()); err == nil {
			t.Fatalf("accepted duplicate or conflicting entry %q", bad)
		}
	}
	if err := m.SetEnabled("vim-browser", true); err != nil {
		t.Fatal(err)
	}
	p, _ := m.PackagePath("vim-browser")
	if err := os.WriteFile(filepath.Join(p, "page.html"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PackagePath("vim-browser"); err == nil {
		t.Fatal("accepted damaged installed file")
	}
	if err := os.Remove(filepath.Join(p, "page.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(p, "page.html")); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnabled("vim-browser", true); err == nil {
		t.Fatal("accepted symlink")
	}
}
func TestManifestAndRegistryValidation(t *testing.T) {
	for _, p := range []string{"../bad", "/abs", "a/../b", "C:/a", "CON.txt", "a.", "a\\b"} {
		if ValidateFilePath(p) == nil {
			t.Errorf("accepted %q", p)
		}
	}
	m := Manifest{SchemaVersion: 1, ID: "vim-browser", Name: "x", Version: "v1.2.3", Kind: "assets", HostAPI: 1, Files: []File{{Path: "manifest.json", Size: 0, SHA256: strings.Repeat("0", 64)}}}
	if m.Validate() == nil {
		t.Fatal("manifest listed itself")
	}
	m.Files[0].Path = "a"
	m.Version = "../../outside"
	if m.Validate() == nil {
		t.Fatal("unsafe version")
	}
	manager := NewManager(t.TempDir())
	for _, v := range []string{"../../escape", "v1.2.3"} {
		reg := fmt.Sprintf(`{"schema":1,"plugins":{"vim-browser":{"id":"vim-browser","name":"x","kind":"assets","version":%q,"sha256":%q,"release_tag":"v1.2.3"}}}`, v, strings.Repeat("0", 64))
		if err := os.WriteFile(manager.registryPath(), []byte(reg), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := manager.List()
		if v == "../../escape" && err == nil {
			t.Fatal("accepted unsafe registry")
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestOnlineDigest(t *testing.T) {
	archive := fixture(t, "vim-browser", nil)
	sum := sha256.Sum256(archive)
	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprint(valid), func(t *testing.T) {
			requests := 0
			m := NewManager(t.TempDir())
			m.Client = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				requests++
				body := ""
				if strings.HasPrefix(req.URL.Host, "api.github.com") {
					digest := fmt.Sprintf("sha256:%x", sum)
					if !valid {
						digest = "sha256:" + strings.Repeat("0", 64)
					}
					body = fmt.Sprintf(`{"tag_name":"v1.2.3","assets":[{"name":"hoshi-plugin-vim-browser.zip","digest":%q,"browser_download_url":"https://github.com/iamcheyan/hoshi/releases/download/v1.2.3/hoshi-plugin-vim-browser.zip","size":%d}]}`, digest, len(archive))
				} else {
					body = string(archive)
				}
				return &http.Response{StatusCode: 200, Body: ioNopCloser{strings.NewReader(body)}, Header: make(http.Header), Request: req}, nil
			})}
			err := m.InstallFromURL(context.Background(), "vim-browser", "", "", "")
			if valid && err != nil || !valid && err == nil {
				t.Fatalf("install: %v", err)
			}
			if requests != 2 {
				t.Fatalf("requests: %d", requests)
			}
		})
	}
}

type ioNopCloser struct{ *strings.Reader }

func (ioNopCloser) Close() error { return nil }
