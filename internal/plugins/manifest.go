package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
)

const ManifestName = "manifest.json"
const MaxManifestBytes = 1 << 20

type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	SchemaVersion int      `json:"schema_version"`
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Version       string   `json:"version"`
	Kind          string   `json:"kind"`
	HostAPI       int      `json:"host_api"`
	MinHost       string   `json:"min_host_version,omitempty"`
	Platforms     []string `json:"platforms,omitempty"`
	Entry         string   `json:"entry,omitempty"`
	Files         []File   `json:"files"`
	Description   string   `json:"description,omitempty"`
	License       string   `json:"license,omitempty"`
}

var idRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,47}$`)
var versionRE = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
var platformRE = regexp.MustCompile(`^(linux|darwin|windows)/(amd64|arm64)$`)

func validVersion(v string) bool {
	m := versionRE.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	for _, part := range strings.Split(m[4], ".") {
		if part == "" {
			continue
		}
		digits := part != ""
		for _, c := range part {
			if c < '0' || c > '9' {
				digits = false
				break
			}
		}
		if digits && len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	return true
}

var digestRE = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

func ParseManifest(r io.Reader) (Manifest, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxManifestBytes+1))
	if err != nil {
		return Manifest{}, err
	}
	if len(data) > MaxManifestBytes {
		return Manifest{}, errors.New("plugin manifest exceeds size limit")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("decode plugin manifest: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return Manifest{}, errors.New("plugin manifest contains trailing data")
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func (m Manifest) Validate() error {
	if m.SchemaVersion != 1 {
		return fmt.Errorf("unsupported plugin schema version %d", m.SchemaVersion)
	}
	if !idRE.MatchString(m.ID) {
		return errors.New("invalid plugin ID")
	}
	if strings.TrimSpace(m.Name) == "" || len(m.Name) > 128 || strings.TrimSpace(m.Version) == "" || !validVersion(m.Version) {
		return errors.New("invalid plugin name or semantic version")
	}
	if m.HostAPI != 1 {
		return fmt.Errorf("unsupported Hoshi plugin API %d", m.HostAPI)
	}
	switch m.Kind {
	case "assets", "executable":
	default:
		return fmt.Errorf("unsupported plugin kind %q", m.Kind)
	}
	if len(m.Files) == 0 || len(m.Files) > 4096 {
		return errors.New("plugin must declare between 1 and 4096 files")
	}
	seen := map[string]bool{}
	total := int64(0)
	for _, f := range m.Files {
		if err := ValidateFilePath(f.Path); err != nil {
			return err
		}
		key := strings.ToLower(f.Path)
		if seen[key] {
			return fmt.Errorf("duplicate plugin file %q", f.Path)
		}
		seen[key] = true
		if f.Path == ManifestName {
			return errors.New("manifest cannot list itself")
		}
		if f.Size < 0 || f.Size > 256<<20 || !digestRE.MatchString(f.SHA256) {
			return fmt.Errorf("invalid size or SHA-256 for plugin file %q", f.Path)
		}
		total += f.Size
		if total > 512<<20 {
			return errors.New("plugin exceeds total installed size limit")
		}
	}
	for name := range seen {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if seen[parent] {
				return fmt.Errorf("file and directory conflict at %q", parent)
			}
		}
	}
	if m.Entry != "" {
		if err := ValidateFilePath(m.Entry); err != nil {
			return err
		}
	}
	if m.Entry != "" && !seen[strings.ToLower(m.Entry)] {
		return errors.New("plugin entry point is not in the file manifest")
	}
	if m.Kind == "executable" && (m.Entry == "" || len(m.Platforms) == 0) {
		return errors.New("executable plugin requires an entry point and supported platforms")
	}
	for _, p := range m.Platforms {
		if !platformRE.MatchString(p) {
			return fmt.Errorf("unsupported plugin platform %q", p)
		}
	}
	if m.MinHost != "" && !validVersion(m.MinHost) {
		return errors.New("invalid minimum host version")
	}
	return nil
}

func ValidateFilePath(name string) error {
	if name == "" || strings.ContainsAny(name, "\\\x00") || path.IsAbs(name) || path.Clean(name) != name || name == "." || strings.HasPrefix(name, "../") {
		return fmt.Errorf("unsafe plugin file path %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		base := strings.TrimRight(part, ". ")
		upper := strings.ToUpper(strings.Split(base, ".")[0])
		reserved := upper == "CON" || upper == "PRN" || upper == "AUX" || upper == "NUL" || len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) && upper[3] >= '1' && upper[3] <= '9'
		if part == "" || part == "." || part == ".." || base != part || strings.ContainsAny(part, ":<>\"|?*") || reserved {
			return fmt.Errorf("unsafe plugin file path %q", name)
		}
	}
	return nil
}

func VerifyFile(want string, data []byte) bool {
	digest := sha256.Sum256(data)
	return digestRE.MatchString(want) && strings.EqualFold(hex.EncodeToString(digest[:]), want)
}
