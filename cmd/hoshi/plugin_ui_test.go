package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"runtime"
	"testing"

	"github.com/iamcheyan/hoshi/internal/plugins"
	"github.com/iamcheyan/hoshi/internal/store"
)

func TestStyleMenuOmitsChatOnlyAndXerjCommandTracksInstall(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := app{cfg: store.Settings{Style: "normal", Tools: true}, lang: "en"}
	has := func(want string) bool {
		for _, c := range a.slashCommands() {
			if c.name == want {
				return true
			}
		}
		return false
	}
	if has("/xerj") {
		t.Fatal("XERJ command shown before plugin install")
	}
	for _, c := range a.slashCommands() {
		if c.name == "/style" {
			for _, sub := range c.subs {
				if sub == store.StyleChatOnly {
					t.Fatal("chat-only shown in response-style command")
				}
			}
		}
	}
	payload := []byte("<html></html>")
	sum := sha256.Sum256(payload)
	manifest := plugins.Manifest{SchemaVersion: 1, ID: "xerj", Name: "XERJ", Version: "1.2.3", Kind: "executable", HostAPI: 1, Entry: "bin/xerj", Platforms: []string{runtime.GOOS + "/" + runtime.GOARCH}, Files: []plugins.File{{Path: "bin/xerj", Size: int64(len(payload)), SHA256: fmt.Sprintf("%x", sum)}}}
	raw, _ := json.Marshal(manifest)
	archive := new(bytes.Buffer)
	zw := zip.NewWriter(archive)
	for name, data := range map[string][]byte{plugins.ManifestName: raw, "bin/xerj": payload} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pluginManager().InstallArchive("xerj", "v1.2.3", archive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if !has("/xerj") {
		t.Fatal("XERJ command missing after plugin install")
	}
}
