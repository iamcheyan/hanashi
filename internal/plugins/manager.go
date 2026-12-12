package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	HostAPIVersion = 1
	MaxArchiveSize = int64(512 << 20)
	MaxFileSize    = int64(256 << 20)
)

type Descriptor struct {
	ID, Name, Description, Repository, ReleaseTag, Asset string
	Kind                                                 string
}
type Installed struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	Kind       string `json:"kind"`
	Enabled    bool   `json:"enabled"`
	ReleaseTag string `json:"release_tag"`
	SHA256     string `json:"sha256"`
}
type registry struct {
	Schema  int                  `json:"schema"`
	Plugins map[string]Installed `json:"plugins"`
}
type Manager struct {
	Root     string
	Client   *http.Client
	Progress func(label string, done, total int64)
}

var rootLocks sync.Map

func (m *Manager) mutex() *sync.Mutex {
	root, err := filepath.Abs(m.Root)
	if err != nil {
		root = filepath.Clean(m.Root)
	}
	lock, _ := rootLocks.LoadOrStore(root, new(sync.Mutex))
	return lock.(*sync.Mutex)
}

var catalog = []Descriptor{
	{ID: "vim-browser", Name: "阅读模式", Description: "Optional Vim-style session browser resources", Repository: "iamcheyan/hoshi", ReleaseTag: "latest", Asset: "hoshi-plugin-vim-browser.zip", Kind: "assets"},
	{ID: "xerj", Name: "XERJ", Description: "Local semantic workspace search engine", Repository: "iamcheyan/hoshi", ReleaseTag: "latest", Asset: "hoshi-plugin-xerj-{os}-{arch}.zip", Kind: "executable"},
	{ID: "ollama-model-search", Name: "Ollama 模型搜索", Description: "Search Ollama Library and download models to a local Ollama instance", Repository: "iamcheyan/hoshi", ReleaseTag: "latest", Asset: "hoshi-plugin-ollama-model-search.zip", Kind: "assets"},
}

func Catalog() []Descriptor { return append([]Descriptor(nil), catalog...) }
func NewManager(root string) *Manager {
	return &Manager{Root: root, Client: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: githubRedirect}}
}
func githubRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 8 || req.URL.Scheme != "https" {
		return errors.New("unsafe plugin redirect")
	}
	switch strings.ToLower(req.URL.Hostname()) {
	case "github.com", "api.github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-releases.githubusercontent.com":
		return nil
	}
	return errors.New("unexpected plugin redirect host")
}
func descriptor(id string) (Descriptor, bool) {
	for _, d := range catalog {
		if d.ID == id {
			return d, true
		}
	}
	return Descriptor{}, false
}
func (m *Manager) registryPath() string { return filepath.Join(m.Root, "registry.json") }
func decodeJSON(data []byte, target any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}
func (m *Manager) load() (registry, error) {
	r := registry{Schema: 1, Plugins: map[string]Installed{}}
	b, err := os.ReadFile(m.registryPath())
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err = decodeJSON(b, &r); err != nil {
		return r, err
	}
	if r.Schema != 1 || r.Plugins == nil {
		return r, errors.New("invalid plugin registry")
	}
	for id, p := range r.Plugins {
		d, ok := descriptor(id)
		if !ok || p.ID != id || !validVersion(p.Version) || !digestRE.MatchString(p.SHA256) || p.Kind != d.Kind || p.Name == "" || !validTag(p.ReleaseTag) {
			return r, errors.New("invalid plugin registry entry")
		}
	}
	return r, nil
}
func (m *Manager) List() ([]Installed, error) {
	mu := m.mutex()
	mu.Lock()
	defer mu.Unlock()
	r, err := m.load()
	if err != nil {
		return nil, err
	}
	out := make([]Installed, 0, len(catalog))
	for _, d := range catalog {
		p, ok := r.Plugins[d.ID]
		if !ok {
			p = Installed{ID: d.ID, Name: d.Name, Kind: d.Kind}
		}
		out = append(out, p)
	}
	return out, nil
}
func (m *Manager) save(r registry) error {
	if err := os.MkdirAll(m.Root, 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(m.Root, ".registry-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), m.registryPath())
}
func (m *Manager) packageDir(id, version string) string {
	return filepath.Join(m.Root, "packages", id, version)
}
func (m *Manager) verifyInstalled(p Installed) (Manifest, error) {
	root := m.packageDir(p.ID, p.Version)
	b, err := readRegular(filepath.Join(root, ManifestName), MaxManifestBytes)
	if err != nil {
		return Manifest{}, err
	}
	h := sha256.Sum256(b)
	if !strings.EqualFold(hex.EncodeToString(h[:]), p.SHA256) {
		return Manifest{}, errors.New("installed manifest checksum mismatch")
	}
	manifest, err := ParseManifest(bytes.NewReader(b))
	if err != nil {
		return Manifest{}, err
	}
	if manifest.ID != p.ID || manifest.Version != p.Version || manifest.Kind != p.Kind || manifest.Name != p.Name || !platformSupported(manifest.Platforms) {
		return Manifest{}, errors.New("installed manifest identity or platform mismatch")
	}
	for _, f := range manifest.Files {
		data, err := readRegular(filepath.Join(root, filepath.FromSlash(f.Path)), MaxFileSize)
		if err != nil {
			return Manifest{}, err
		}
		if int64(len(data)) != f.Size || !VerifyFile(f.SHA256, data) {
			return Manifest{}, fmt.Errorf("installed plugin file checksum mismatch: %s", f.Path)
		}
	}
	return manifest, nil
}
func readRegular(name string, limit int64) ([]byte, error) {
	// Refuse symlinks in every path component, not just at the leaf.
	for parent := filepath.Dir(name); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		info, err := os.Lstat(parent)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("unsafe plugin directory")
		}
	}
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("unsafe or oversized plugin file")
	}
	return os.ReadFile(name)
}
func (m *Manager) SetEnabled(id string, enabled bool) error {
	mu := m.mutex()
	mu.Lock()
	defer mu.Unlock()
	unlock, err := m.lockRegistry()
	if err != nil {
		return err
	}
	defer unlock()
	if _, ok := descriptor(id); !ok {
		return fmt.Errorf("unknown plugin %q", id)
	}
	r, err := m.load()
	if err != nil {
		return err
	}
	p, ok := r.Plugins[id]
	if !ok {
		return errors.New("plugin is not installed")
	}
	if enabled {
		if _, err = m.verifyInstalled(p); err != nil {
			return err
		}
	}
	p.Enabled = enabled
	r.Plugins[id] = p
	return m.save(r)
}
func (m *Manager) Remove(id string) error {
	mu := m.mutex()
	mu.Lock()
	defer mu.Unlock()
	unlock, err := m.lockRegistry()
	if err != nil {
		return err
	}
	defer unlock()
	if _, ok := descriptor(id); !ok {
		return fmt.Errorf("unknown plugin %q", id)
	}
	r, err := m.load()
	if err != nil {
		return err
	}
	if _, ok := r.Plugins[id]; !ok {
		return nil
	}
	// Move the installed tree aside before committing the registry update.
	dir := filepath.Join(m.Root, "packages", id)
	backup := filepath.Join(m.Root, ".remove-"+id)
	if _, err = os.Lstat(backup); err == nil {
		return errors.New("plugin removal backup already exists")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.Rename(dir, backup); err != nil {
		return err
	}
	delete(r.Plugins, id)
	if err = m.save(r); err != nil {
		_ = os.Rename(backup, dir)
		return err
	}
	return os.RemoveAll(backup)
}
func (m *Manager) PackagePath(id string) (string, error) {
	mu := m.mutex()
	mu.Lock()
	defer mu.Unlock()
	if _, ok := descriptor(id); !ok {
		return "", errors.New("unknown plugin")
	}
	r, err := m.load()
	if err != nil {
		return "", err
	}
	p, ok := r.Plugins[id]
	if !ok || !p.Enabled {
		return "", errors.New("plugin is not enabled")
	}
	if _, err = m.verifyInstalled(p); err != nil {
		return "", err
	}
	return m.packageDir(id, p.Version), nil
}
func (m *Manager) ResolveEntry(id string) (string, error) {
	dir, err := m.PackagePath(id)
	if err != nil {
		return "", err
	}
	b, err := readRegular(filepath.Join(dir, ManifestName), MaxManifestBytes)
	if err != nil {
		return "", err
	}
	manifest, err := ParseManifest(bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	if manifest.Kind != "executable" || manifest.Entry == "" {
		return "", errors.New("plugin has no executable entry")
	}
	return filepath.Join(dir, filepath.FromSlash(manifest.Entry)), nil
}
func validTag(tag string) bool {
	if tag == "" || tag == "." || tag == ".." || len(tag) > 128 {
		return false
	}
	for _, c := range tag {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' || c == '+') {
			return false
		}
	}
	return true
}
func (m *Manager) client() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: 5 * time.Minute, CheckRedirect: githubRedirect}
}
func (m *Manager) fetch(ctx context.Context, address string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plugin request returned %s", resp.Status)
	}
	if resp.ContentLength > limit {
		return nil, errors.New("plugin response exceeds limit")
	}
	reader := io.Reader(resp.Body)
	if m.Progress != nil {
		label := path.Base(req.URL.Path)
		m.Progress(label, 0, max(0, resp.ContentLength))
		reader = &progressReader{Reader: resp.Body, report: m.Progress, label: label, total: max(0, resp.ContentLength)}
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("plugin response exceeds limit")
	}
	return data, nil
}
func (m *Manager) InstallFromURL(ctx context.Context, id, tag, assetName, downloadURL string) error {
	d, ok := descriptor(id)
	if !ok {
		return errors.New("unknown plugin")
	}
	if tag == "" {
		tag = "latest"
	}
	if tag != "latest" && !validTag(tag) {
		return errors.New("invalid plugin release tag")
	}
	if assetName == "" {
		assetName = d.Asset
	}
	assetName = strings.ReplaceAll(strings.ReplaceAll(assetName, "{os}", runtime.GOOS), "{arch}", runtime.GOARCH)
	if path.Base(assetName) != assetName || !strings.HasSuffix(assetName, ".zip") {
		return errors.New("invalid release asset name")
	}
	endpoint := "https://api.github.com/repos/" + d.Repository + "/releases/"
	if tag == "latest" {
		endpoint += "latest"
	} else {
		endpoint += "tags/" + url.PathEscape(tag)
	}
	data, err := m.fetch(ctx, endpoint, 1<<20)
	if err != nil {
		return err
	}
	var release struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
			URL    string `json:"browser_download_url"`
			Size   int64  `json:"size"`
		} `json:"assets"`
	}
	// GitHub adds metadata fields over time.
	if err = json.Unmarshal(data, &release); err != nil {
		return err
	}
	if !validTag(release.Tag) || tag != "latest" && release.Tag != tag {
		return errors.New("invalid release tag metadata")
	}
	for _, a := range release.Assets {
		if a.Name != assetName {
			continue
		}
		want, ok := strings.CutPrefix(a.Digest, "sha256:")
		if !ok || !digestRE.MatchString(want) || a.Size < 0 || a.Size > MaxArchiveSize {
			return errors.New("invalid GitHub asset digest or size")
		}
		expected := "https://github.com/" + d.Repository + "/releases/download/" + url.PathEscape(release.Tag) + "/" + url.PathEscape(assetName)
		if a.URL != expected || downloadURL != "" && downloadURL != expected {
			return errors.New("unexpected release asset URL")
		}
		archive, err := m.fetch(ctx, expected, MaxArchiveSize)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(archive)
		if !strings.EqualFold(want, hex.EncodeToString(sum[:])) {
			return errors.New("GitHub asset digest mismatch")
		}
		if m.Progress != nil {
			m.Progress("Verifying and installing "+id, 0, 0)
		}
		return m.InstallArchive(id, release.Tag, archive)
	}
	return errors.New("release asset not found")
}
func platformSupported(platforms []string) bool {
	if len(platforms) == 0 {
		return true
	}
	for _, p := range platforms {
		if p == runtime.GOOS+"/"+runtime.GOARCH {
			return true
		}
	}
	return false
}
func (m *Manager) InstallArchive(id, tag string, data []byte) error {
	mu := m.mutex()
	mu.Lock()
	defer mu.Unlock()
	unlock, err := m.lockRegistry()
	if err != nil {
		return err
	}
	defer unlock()
	d, ok := descriptor(id)
	if !ok {
		return errors.New("unknown plugin")
	}
	if !validTag(tag) {
		return errors.New("invalid plugin release tag")
	}
	if len(data) < 4 || int64(len(data)) > MaxArchiveSize || !bytes.Equal(data[:4], []byte("PK\x03\x04")) {
		return errors.New("invalid ZIP plugin archive")
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	if len(r.File) > 4097 {
		return errors.New("too many archive entries")
	}
	entries := map[string]*zip.File{}
	dirs := map[string]bool{}
	folded := map[string]bool{}
	var total int64
	for _, f := range r.File {
		name := strings.TrimSuffix(f.Name, "/")
		if err = ValidateFilePath(name); err != nil {
			return err
		}
		if folded[strings.ToLower(name)] {
			return errors.New("duplicate archive entry")
		}
		folded[strings.ToLower(name)] = true
		if _, ok := entries[name]; ok {
			return errors.New("duplicate archive entry")
		}
		if dirs[name] {
			return errors.New("duplicate archive entry")
		}
		if f.FileInfo().IsDir() {
			dirs[name] = true
			continue
		}
		if !f.Mode().IsRegular() {
			return errors.New("unsupported archive file type")
		}
		if f.UncompressedSize64 > uint64(MaxFileSize) || total > MaxArchiveSize-int64(f.UncompressedSize64) {
			return errors.New("extraction size limit exceeded")
		}
		total += int64(f.UncompressedSize64)
		entries[name] = f
	}
	mf := entries[ManifestName]
	if mf == nil || mf.UncompressedSize64 > MaxManifestBytes {
		return errors.New("missing or oversized manifest")
	}
	mb, err := zipBytes(mf, MaxManifestBytes)
	if err != nil {
		return err
	}
	manifest, err := ParseManifest(bytes.NewReader(mb))
	if err != nil {
		return err
	}
	if manifest.ID != id || manifest.Kind != d.Kind || !platformSupported(manifest.Platforms) {
		return errors.New("plugin identity, kind or platform mismatch")
	}
	if len(entries) != len(manifest.Files)+1 {
		return errors.New("archive contains undeclared files")
	}
	for _, f := range manifest.Files {
		z := entries[f.Path]
		if z == nil || z.UncompressedSize64 != uint64(f.Size) {
			return fmt.Errorf("missing or invalid plugin file %q", f.Path)
		}
	}
	for name := range entries {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if _, exists := entries[parent]; exists {
				return errors.New("archive file and directory conflict")
			}
		}
	}
	for name := range dirs {
		if _, ok := entries[name]; ok {
			return errors.New("directory and file conflict")
		}
		valid := false
		for file := range entries {
			if strings.HasPrefix(file, name+"/") {
				valid = true
				break
			}
		}
		if !valid {
			return errors.New("undeclared directory")
		}
	}
	if err = os.MkdirAll(m.Root, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(m.Root, ".plugin-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for name, z := range entries {
		limit := MaxFileSize
		if name == ManifestName {
			limit = MaxManifestBytes
		}
		content, e := zipBytes(z, limit)
		if e != nil {
			return e
		}
		if name != ManifestName {
			for _, f := range manifest.Files {
				if f.Path == name && (int64(len(content)) != f.Size || !VerifyFile(f.SHA256, content)) {
					return fmt.Errorf("plugin file checksum mismatch: %s", name)
				}
			}
		}
		dest := filepath.Join(tmp, filepath.FromSlash(name))
		if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
			return e
		}
		mode := os.FileMode(0600)
		if manifest.Kind == "executable" && name == manifest.Entry {
			mode = 0700
		}
		if e = os.WriteFile(dest, content, mode); e != nil {
			return e
		}
	}
	rstate, err := m.load()
	if err != nil {
		return err
	}
	dest := m.packageDir(id, manifest.Version)
	sum := sha256.Sum256(mb)
	if _, err = os.Lstat(dest); err == nil {
		p, ok := rstate.Plugins[id]
		if ok && p.Version == manifest.Version && strings.EqualFold(p.SHA256, hex.EncodeToString(sum[:])) {
			_, err = m.verifyInstalled(p)
			return err
		}
		return errors.New("plugin version already exists")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	if err = os.Rename(tmp, dest); err != nil {
		return err
	}
	rstate.Plugins[id] = Installed{ID: id, Name: manifest.Name, Version: manifest.Version, Kind: manifest.Kind, ReleaseTag: tag, SHA256: hex.EncodeToString(sum[:])}
	if err = m.save(rstate); err != nil {
		_ = os.RemoveAll(dest)
		return err
	}
	return nil
}
func zipBytes(f *zip.File, limit int64) ([]byte, error) {
	in, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	b, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit || uint64(len(b)) != f.UncompressedSize64 {
		return nil, errors.New("archive entry size mismatch")
	}
	return b, nil
}
