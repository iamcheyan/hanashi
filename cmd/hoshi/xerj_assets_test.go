package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestXerjAssetSelection(t *testing.T) {
	asset, format, err := xerjAsset()
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		if err == nil {
			t.Fatal("unsupported architecture accepted")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" && format != "zip" || runtime.GOOS != "windows" && format != "tar.gz" {
		t.Fatalf("unexpected archive format %q", format)
	}
	if asset == "" {
		t.Fatal("empty release asset")
	}
	if xerjBinarySHA256(asset) == "" {
		t.Fatalf("missing pinned executable checksum for %q", asset)
	}
}

func TestXerjPinnedOfficialChecksums(t *testing.T) {
	checksums := []string{
		"xerj-aarch64-apple-darwin.tar.gz", "xerj-x86_64-apple-darwin.tar.gz",
		"xerj-aarch64-pc-windows-msvc.zip", "xerj-x86_64-pc-windows-msvc.zip",
		"xerj-aarch64-unknown-linux-musl.tar.gz", "xerj-x86_64-unknown-linux-musl.tar.gz",
	}
	for _, asset := range checksums {
		name := "xerj-" + xerjVersion + "-" + strings.TrimPrefix(asset, "xerj-")
		if len(xerjBinarySHA256(name)) != 64 {
			t.Errorf("missing checksum for %s", asset)
		}
	}
}

func TestExtractTarGzRejectsTraversalAndExtractsBundle(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tarWriter := tar.NewWriter(gz)
	entries := []struct{ name, body string }{{"bundle/bundle.json", "{}"}, {"../outside", "bad"}}
	for _, entry := range entries {
		_ = tarWriter.WriteHeader(&tar.Header{Name: entry.name, Mode: 0600, Size: int64(len(entry.body)), Typeflag: tar.TypeReg})
		_, _ = tarWriter.Write([]byte(entry.body))
	}
	_ = tarWriter.Close()
	_ = gz.Close()
	dest := filepath.Join(t.TempDir(), "model")
	if err := extractTarGz(compressed.Bytes(), dest, true); err == nil {
		t.Fatal("accepted traversal archive")
	}
	if _, err := os.Stat(filepath.Join(dest, "bundle.json")); err != nil {
		t.Fatalf("first valid entry missing: %v", err)
	}
}

func TestExtractZipRejectsTraversal(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	f, err := writer.Create("../escape")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("bad"))
	_ = writer.Close()
	if err := extractZip(archive.Bytes(), t.TempDir()); err == nil {
		t.Fatal("accepted traversal archive")
	}
}

func TestExtractZipStripsReleaseDirectory(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	f, err := writer.Create("xerj-release/xerj.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("binary")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	destination := t.TempDir()
	if err := extractZip(archive.Bytes(), destination); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(destination, "xerj.exe")); err != nil || string(data) != "binary" {
		t.Fatalf("extracted executable = %q, %v", data, err)
	}
}
