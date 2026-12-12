// Command package-plugins builds release plugin archives using only the Go standard library.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const xerjVersion = "1.0.0-rc.105"
const maxArchive = 256 << 20

type fileRecord struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type manifest struct {
	SchemaVersion int          `json:"schema_version"`
	ID            string       `json:"id"`
	Name          string       `json:"name"`
	Version       string       `json:"version"`
	Kind          string       `json:"kind"`
	HostAPI       int          `json:"host_api"`
	Platforms     []string     `json:"platforms"`
	Entry         string       `json:"entry"`
	Files         []fileRecord `json:"files"`
	Description   string       `json:"description"`
	License       string       `json:"license"`
}
type payload struct {
	data       []byte
	executable bool
}

var platforms = []string{"linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64", "darwin/amd64", "darwin/arm64"}

func main() {
	root := flag.String("root", ".", "repository source directory")
	out := flag.String("out", "dist/plugins", "output directory")
	version := flag.String("version", "0.0.0-dev", "Hoshi release semantic version")
	skip := flag.Bool("skip-xerj", false, "build only local asset plugins (no downloads)")
	flag.Parse()
	if err := run(*root, *out, strings.TrimPrefix(*version, "v"), *skip); err != nil {
		fmt.Fprintln(os.Stderr, "package plugins:", err)
		os.Exit(1)
	}
}

func run(root, out, version string, skip bool) error {
	semver := regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
	match := semver.FindStringSubmatch(version)
	if match == nil {
		return fmt.Errorf("invalid semantic version %q", version)
	}
	for _, p := range strings.Split(match[4], ".") {
		if len(p) > 1 && p[0] == '0' && strings.Trim(p, "0123456789") == "" {
			return fmt.Errorf("invalid semantic version %q", version)
		}
	}
	if err := os.MkdirAll(out, 0755); err != nil {
		return err
	}
	for _, spec := range []struct{ id, name, entry, description string }{
		{"vim-browser", "阅读模式", "browser.json", "Optional reading-mode navigation resources; terminal rendering remains in the host."},
		{"ollama-model-search", "Ollama 模型搜索", "search.json", "Search the Ollama Library and download selected models to a local Ollama server."},
	} {
		data, err := os.ReadFile(filepath.Join(root, "plugins", spec.id, spec.entry))
		if err != nil {
			return err
		}
		m := manifest{SchemaVersion: 1, ID: spec.id, Name: spec.name, Version: version, Kind: "assets", HostAPI: 1, Platforms: platforms, Entry: spec.entry, Description: spec.description, License: "NOASSERTION"}
		if err := writeZip(filepath.Join(out, "hoshi-plugin-"+spec.id+".zip"), m, map[string]payload{spec.entry: {data: data}}); err != nil {
			return err
		}
	}
	if skip {
		return nil
	}
	hashes, err := sourceHashes(filepath.Join(root, "cmd", "hoshi", "xerj_assets.go"))
	if err != nil {
		return err
	}
	notice, err := os.ReadFile(filepath.Join(root, "plugins", "xerj", "NOTICE"))
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	for _, platform := range platforms {
		parts := strings.Split(platform, "/")
		arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[parts[1]]
		target := map[string]string{"linux": "unknown-linux-musl.tar.gz", "darwin": "apple-darwin.tar.gz", "windows": "pc-windows-msvc.zip"}[parts[0]]
		suffix := arch + "-" + target
		want := hashes[suffix]
		if want == "" {
			return fmt.Errorf("missing pinned hash for %s", suffix)
		}
		name := "xerj-" + xerjVersion + "-" + suffix
		fmt.Fprintln(os.Stderr, "Downloading and verifying", name)
		data, err := download(client, "https://github.com/xerj-org/xerj/releases/download/v"+xerjVersion+"/"+name)
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != want {
			return fmt.Errorf("XERJ archive checksum mismatch: %s", name)
		}
		binary := "xerj"
		if parts[0] == "windows" {
			binary += ".exe"
		}
		files, err := unpack(data, strings.HasSuffix(name, ".zip"), binary)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		files["NOTICE"] = payload{data: notice}
		m := manifest{SchemaVersion: 1, ID: "xerj", Name: "XERJ", Version: xerjVersion, Kind: "executable", HostAPI: 1, Platforms: []string{platform}, Entry: "bin/" + binary, Description: "Pinned XERJ lexical search executable. No runtime is downloaded after installation.", License: "Apache-2.0"}
		if err := writeZip(filepath.Join(out, "hoshi-plugin-xerj-"+strings.ReplaceAll(platform, "/", "-")+".zip"), m, files); err != nil {
			return err
		}
	}
	return nil
}

// Read the host's existing archive pins instead of maintaining another hash table.
func sourceHashes(filename string) (map[string]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), filename, nil, 0)
	if err != nil {
		return nil, err
	}
	hashes := map[string]string{}
	version := ""
	ast.Inspect(f, func(n ast.Node) bool {
		if v, ok := n.(*ast.ValueSpec); ok {
			for i, name := range v.Names {
				if name.Name == "xerjVersion" && i < len(v.Values) {
					if lit, ok := v.Values[i].(*ast.BasicLit); ok {
						version, _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "xerjBinarySHA256" {
			return true
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			k, kok := kv.Key.(*ast.BasicLit)
			v, vok := kv.Value.(*ast.BasicLit)
			if kok && vok {
				key, e1 := strconv.Unquote(k.Value)
				value, e2 := strconv.Unquote(v.Value)
				if e1 == nil && e2 == nil {
					hashes[key] = value
				}
			}
			return true
		})
		return false
	})
	if version != xerjVersion || len(hashes) != 6 {
		return nil, errors.New("XERJ source version or six archive pins do not match the packaging contract")
	}
	for _, hash := range hashes {
		if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(hash) {
			return nil, errors.New("invalid XERJ archive pin")
		}
	}
	return hashes, nil
}

func download(client *http.Client, url string) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	return boundedRead(resp.Body)
}
func boundedRead(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxArchive+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxArchive {
		return nil, errors.New("archive or entry exceeds size limit")
	}
	return data, nil
}

func unpack(data []byte, isZip bool, binary string) (map[string]payload, error) {
	files := map[string]payload{}
	licenses := 0
	total := 0
	add := func(name string, r io.Reader) error {
		if strings.Contains(name, "\\") || path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "../") {
			return fmt.Errorf("unsafe upstream path %q", name)
		}
		base := path.Base(name)
		upper := strings.ToUpper(base)
		dest := ""
		if base == binary {
			dest = "bin/" + binary
		} else if strings.HasPrefix(upper, "LICENSE") || strings.HasPrefix(upper, "COPYING") || strings.HasPrefix(upper, "NOTICE") {
			dest = "licenses/" + name
			licenses++
		} else if base == "README.md" {
			dest = "upstream/" + name
		}
		if dest == "" {
			return nil
		}
		if _, ok := files[dest]; ok {
			return fmt.Errorf("duplicate upstream file %q", dest)
		}
		content, err := boundedRead(r)
		if err != nil {
			return err
		}
		total += len(content)
		if total > 512<<20 {
			return errors.New("XERJ payload exceeds installed size limit")
		}
		files[dest] = payload{data: content, executable: base == binary}
		return nil
	}
	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			if !f.Mode().IsRegular() {
				return nil, errors.New("non-regular upstream file")
			}
			r, err := f.Open()
			if err != nil {
				return nil, err
			}
			err = add(f.Name, r)
			closeErr := r.Close()
			if err != nil {
				return nil, err
			}
			if closeErr != nil {
				return nil, closeErr
			}
		}
	} else {
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			if h.Typeflag == tar.TypeDir {
				continue
			}
			if h.Typeflag != tar.TypeReg {
				return nil, errors.New("non-regular upstream file")
			}
			if err := add(h.Name, tr); err != nil {
				return nil, err
			}
		}
	}
	if _, ok := files["bin/"+binary]; !ok || licenses == 0 {
		return nil, errors.New("upstream archive is missing its executable or licenses")
	}
	return files, nil
}

func writeZip(filename string, m manifest, files map[string]payload) error {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := files[name]
		m.Files = append(m.Files, fileRecord{Path: name, Size: int64(len(p.data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(p.data))})
	}
	metadata, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	files["manifest.json"] = payload{data: append(metadata, '\n')}
	names = append([]string{"manifest.json"}, names...)
	f, err := os.CreateTemp(filepath.Dir(filename), ".plugin-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	zw := zip.NewWriter(f)
	for _, name := range names {
		p := files[name]
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetModTime(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC))
		h.SetMode(0644)
		if p.executable {
			h.SetMode(0755)
		}
		w, e := zw.CreateHeader(h)
		if e == nil {
			_, e = w.Write(p.data)
		}
		if e != nil {
			zw.Close()
			f.Close()
			return e
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filename); err != nil {
		return err
	}
	fmt.Println(filename)
	return nil
}
