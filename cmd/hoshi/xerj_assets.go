package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/iamcheyan/hoshi/internal/terminal"
)

const (
	xerjVersion    = "1.0.0-rc.105"
	xerjReleaseURL = "https://github.com/xerj-org/xerj/releases/download/v" + xerjVersion
)

type xerjAssetProgressReader struct {
	reader      io.Reader
	progress    *terminal.Progress
	label       string
	total, done int64
}

func (r *xerjAssetProgressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.done += int64(n)
	r.progress.Set(r.label, r.done, r.total)
	return n, err
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func xerjAsset() (string, string, error) {
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return "", "", errors.New("XERJ currently supports amd64 and arm64")
	}
	if arch == "amd64" {
		arch = "x86_64"
	} else {
		arch = "aarch64"
	}
	switch runtime.GOOS {
	case "linux":
		return fmt.Sprintf("xerj-%s-%s-unknown-linux-musl.tar.gz", xerjVersion, arch), "tar.gz", nil
	case "darwin":
		return fmt.Sprintf("xerj-%s-%s-apple-darwin.tar.gz", xerjVersion, arch), "tar.gz", nil
	case "windows":
		return fmt.Sprintf("xerj-%s-%s-pc-windows-msvc.zip", xerjVersion, arch), "zip", nil
	default:
		return "", "", errors.New("XERJ is unavailable on this operating system")
	}
}

func xerjBinarySHA256(asset string) string {
	return map[string]string{
		"aarch64-apple-darwin.tar.gz":       "2eb5834b859bdbeef39122f53a260007ec60f444927deddfd0dd7f6451d4ce15",
		"x86_64-apple-darwin.tar.gz":        "333563556786272f14763255f2db70f6cac19763205e362397ae2e688ecec1e9",
		"aarch64-pc-windows-msvc.zip":       "549b5b6d268c12f595c0b7fda65f291e2500144382e8dc508b33bc51f25ea46d",
		"x86_64-pc-windows-msvc.zip":        "f478ac4d7b2f10602445d987ddd20ab1451edb80d36e732068dc533f5e3b86ca",
		"aarch64-unknown-linux-musl.tar.gz": "691f1bab98cf35ecca1ccc658cec81ffc195e6bb7c363c92c38c11d0bea6c027",
		"x86_64-unknown-linux-musl.tar.gz":  "52917124e506d9d25eaa0d8386c094f18a599fdd29a17b8c7c0bb2dd9ba21144",
	}[strings.TrimPrefix(asset, "xerj-"+xerjVersion+"-")]
}

func downloadXerjAsset(ctx context.Context, root, name string, expected int64, progress *terminal.Progress) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, xerjReleaseURL+"/"+name, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("XERJ download failed: %s", resp.Status)
	}
	if expected <= 0 {
		expected = resp.ContentLength
	}
	if expected > 0 {
		progress.Set("Downloading "+name, 0, expected)
	}
	temp, err := os.CreateTemp(root, ".xerj-download-*.tmp")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(temp.Name())
		}
	}()
	reader := &xerjAssetProgressReader{reader: io.LimitReader(resp.Body, 500<<20), progress: progress, label: "Downloading " + name, total: expected}
	_, copyErr := io.Copy(temp, reader)
	closeErr := temp.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	keep = true
	return temp.Name(), nil
}

func extractTarGz(data []byte, destination string, stripRoot bool) error {
	return extractTarGzReader(bytes.NewReader(data), destination, stripRoot)
}

func extractTarGzFile(path, destination string, stripRoot bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractTarGzReader(f, destination, stripRoot)
}

func extractTarGzReader(reader io.Reader, destination string, stripRoot bool) error {
	gz, err := gzip.NewReader(reader)
	if err != nil {
		return errors.New("invalid XERJ archive")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("invalid XERJ archive")
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return errors.New("unsafe path in XERJ archive")
		}
		if stripRoot {
			parts := strings.SplitN(name, string(filepath.Separator), 2)
			if len(parts) == 2 {
				name = parts[1]
			} else {
				name = "."
			}
		} else if parts := strings.Split(name, string(filepath.Separator)); len(parts) > 1 {
			name = filepath.Join(parts[1:]...)
		}
		if name == "." || name == "" {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return errors.New("unsafe path in XERJ archive")
		}
		target := filepath.Join(destination, name)
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if h.Size < 0 || h.Size > 500<<20 {
			return errors.New("XERJ archive entry is too large")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.CopyN(f, tr, h.Size)
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil {
			return errors.New("cannot extract XERJ archive")
		}
		if strings.EqualFold(filepath.Base(target), "xerj") {
			_ = os.Chmod(target, 0700)
		}
	}
	return nil
}

func extractZip(data []byte, destination string) error {
	return extractZipReader(bytes.NewReader(data), int64(len(data)), destination, true)
}

func extractZipFile(path, destination string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return extractZipReader(f, info.Size(), destination, true)
}

func extractZipReader(reader io.ReaderAt, size int64, destination string, stripRoot bool) error {
	r, err := zip.NewReader(reader, size)
	if err != nil {
		return errors.New("invalid XERJ archive")
	}
	for _, f := range r.File {
		name := filepath.Clean(filepath.FromSlash(f.Name))
		if strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			return errors.New("unsafe path in XERJ archive")
		}
		if stripRoot {
			parts := strings.SplitN(name, string(filepath.Separator), 2)
			if len(parts) == 2 {
				name = parts[1]
			} else {
				name = "."
			}
		}
		if name == "." || name == "" {
			continue
		}
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		target := filepath.Join(destination, name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		src, err := f.Open()
		if err != nil {
			return err
		}
		dst, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			src.Close()
			return err
		}
		_, copyErr := io.Copy(dst, io.LimitReader(src, 500<<20))
		src.Close()
		closeErr := dst.Close()
		if copyErr != nil || closeErr != nil {
			return errors.New("cannot extract XERJ archive")
		}
		if strings.EqualFold(filepath.Base(target), "xerj.exe") {
			_ = os.Chmod(target, 0700)
		}
	}
	return nil
}

func xerjBinaryPath(root string) string {
	name := "xerj"
	if runtime.GOOS == "windows" {
		name = "xerj.exe"
	}
	return filepath.Join(root, "bin", name)
}
