package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

// AgentDir resolves Pi's agent configuration directory: PI_CODING_AGENT_DIR or
// ~/.pi/agent.
func AgentDir() string {
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" {
		return resolvePath(dir, "")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".pi", "agent")
}

// SessionsRoot is Pi's sessions directory (agentDir/sessions).
func SessionsRoot(agentDir string) string {
	if agentDir == "" {
		agentDir = AgentDir()
	}
	return filepath.Join(agentDir, "sessions")
}

// DefaultDir returns Pi's default per-cwd session directory:
// <agentDir>/sessions/--<cwd with separators replaced>--.
func DefaultDir(cwd, agentDir string) string {
	abs, err := filepath.Abs(cwd)
	if err == nil {
		cwd = abs
	}
	clean := filepath.Clean(cwd)
	trimmed := strings.TrimLeft(clean, `/\`)
	replacer := strings.NewReplacer("/", "-", `\`, "-", ":", "-")
	return filepath.Join(SessionsRoot(agentDir), "--"+replacer.Replace(trimmed)+"--")
}

// EnvSessionDir is Pi's session directory override environment variable.
const EnvSessionDir = "PI_CODING_AGENT_SESSION_DIR"

// ResolveOverride applies Pi's CLI, environment, project and user settings precedence.
func ResolveOverride(cwd, explicit, agentDir string) string {
	if explicit != "" {
		return resolvePath(explicit, cwd)
	}
	if env := os.Getenv(EnvSessionDir); env != "" {
		return resolvePath(env, cwd)
	}
	if setting := settingsSessionDir(filepath.Join(cwd, ".pi", "settings.json")); setting != nil {
		return resolvePath(*setting, cwd)
	}
	if agentDir == "" {
		agentDir = AgentDir()
	}
	if setting := settingsSessionDir(filepath.Join(agentDir, "settings.json")); setting != nil {
		return resolvePath(*setting, cwd)
	}
	return ""
}

// ResolveConfiguredDir applies CLI and environment overrides to merged settings.
func ResolveConfiguredDir(cwd, explicit, setting string) string {
	if explicit != "" {
		return resolvePath(explicit, cwd)
	}
	if env := os.Getenv(EnvSessionDir); env != "" {
		return resolvePath(env, cwd)
	}
	return resolvePath(setting, cwd)
}

func resolvePath(path, cwd string) string {
	if path == "" {
		return ""
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~\\") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimLeft(path[1:], "/\\"))
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

func settingsSessionDir(path string) *string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 4<<20 {
		return nil
	}
	var settings struct {
		SessionDir *string `json:"sessionDir"`
	}
	if json.Unmarshal(data, &settings) != nil {
		return nil
	}
	return settings.SessionDir
}

// Info mirrors Pi's SessionInfo used by the session picker.
type Info struct {
	Path         string
	ID           string
	CWD          string
	Name         string
	ParentPath   string
	Created      time.Time
	Modified     time.Time
	MessageCount int
	FirstMessage string
	AllText      string
}

// ListSessions scans dir for *.jsonl sessions, newest first. Unreadable or
// invalid files are skipped, matching Pi's best-effort discovery.
func ListSessions(dir string) []Info {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Info
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		path := filepath.Join(dir, name)
		if info, ok := ReadInfo(path); ok {
			out = append(out, info)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Modified.Equal(out[j].Modified) {
			return out[i].Path > out[j].Path
		}
		return out[i].Modified.After(out[j].Modified)
	})
	return out
}

// ReadInfo reads session metadata without building the full tree.
func ReadInfo(path string) (Info, bool) {
	file, err := os.Open(path)
	if err != nil {
		return Info{}, false
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return Info{}, false
	}
	header, raws, err := readSession(path, false)
	if err != nil {
		return Info{}, false
	}
	info := Info{Path: path, ID: header.ID, CWD: header.CWD, ParentPath: header.ParentSession}
	if t, err := parseISOTime(header.Timestamp); err == nil {
		info.Created = time.UnixMilli(t).UTC()
		info.Modified = info.Created
	}
	var all []string
	var lastActivity int64
	for _, raw := range raws[1:] {
		var e Entry
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		e.Raw = raw
		switch e.Type {
		case TypeSessionInfo:
			var meta struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &meta) == nil {
				info.Name = strings.TrimSpace(meta.Name)
			}
		case TypeMessage:
			info.MessageCount++
			var msg struct {
				Role      string          `json:"role"`
				Content   json.RawMessage `json:"content"`
				Timestamp int64           `json:"timestamp"`
			}
			if json.Unmarshal(e.Message, &msg) != nil {
				continue
			}
			if msg.Timestamp > lastActivity {
				lastActivity = msg.Timestamp
			}
			if msg.Role != pimsg.RoleUser && msg.Role != pimsg.RoleAssistant {
				continue
			}
			text := extractText(msg.Content)
			if text == "" {
				continue
			}
			all = append(all, text)
			if info.FirstMessage == "" && msg.Role == pimsg.RoleUser {
				info.FirstMessage = text
			}
		}
	}
	if lastActivity > 0 {
		info.Modified = time.UnixMilli(lastActivity).UTC()
	}
	if info.FirstMessage == "" {
		info.FirstMessage = "(no messages)"
	}
	info.AllText = strings.Join(all, " ")
	return info, true
}

func extractText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var blocks []pimsg.Content
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Type == pimsg.BlockText && block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// FindMostRecent returns the newest session in dir, optionally restricted to a
// cwd. Pi applies that filter only for custom directories.
func FindMostRecent(dir, cwd string) string {
	var want string
	if cwd != "" {
		if abs, err := filepath.Abs(cwd); err == nil {
			want = filepath.Clean(abs)
		}
	}
	for _, info := range ListSessions(dir) {
		if want == "" || samePath(info.CWD, want) {
			return info.Path
		}
	}
	return ""
}

// FindByID returns the file whose header id matches, optionally filtered by cwd.
func FindByID(dir, id, cwd string) string {
	var want string
	if cwd != "" {
		if abs, err := filepath.Abs(cwd); err == nil {
			want = filepath.Clean(abs)
		}
	}
	for _, info := range ListSessions(dir) {
		if info.ID != id {
			continue
		}
		if want != "" && !samePath(info.CWD, want) {
			continue
		}
		return info.Path
	}
	return ""
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA == nil {
		a = absA
	}
	if errB == nil {
		b = absB
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// ListAllSessions scans every project directory under the sessions root.
func ListAllSessions(root string) []Info {
	if root == "" {
		root = SessionsRoot("")
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []Info
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		out = append(out, ListSessions(filepath.Join(root, dir.Name()))...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Modified.After(out[j].Modified) })
	return out
}

// CreateAt starts a session at the exact path passed to --session.
func CreateAt(path, cwd, dir string) (*Manager, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("session path must be absolute")
	}
	info, err := os.Lstat(path)
	if err == nil && (!info.Mode().IsRegular() || info.Size() != 0) {
		return nil, os.ErrExist
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	m, err := Create(cwd, dir)
	if err != nil {
		return nil, err
	}
	m.path = path
	if info != nil {
		m.snapshot = info
		if err := m.rewriteLocked(); err != nil {
			return nil, err
		}
		m.flushed = true
	}
	return m, nil
}

func parseISOTime(value string) (int64, error) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UnixMilli(), nil
		}
	}
	return 0, errors.New("invalid ISO timestamp")
}
