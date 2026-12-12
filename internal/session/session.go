// Package session implements Pi Coding Agent's session v3 JSONL model.
//
// Behaviour follows packages/coding-agent/src/core/session-manager.ts at Pi
// commit 902cd683 and docs/session-format.md: an append-only tree of entries
// identified by id/parentId, a movable leaf, compaction-aware context
// projection, branch-local context edits, labels, and fork semantics.
//
// Entries are retained as raw JSON lines so unknown entry types and unknown
// message fields round-trip byte-for-byte. Decoding is only used for
// navigation, projection and typed helpers.
package session

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Version is the Pi session format version this package reads and writes.
const Version = 3

const (
	maxSessionBytes    = 256 << 20
	maxHeaderScanBytes = 1 << 20
	defaultReadBuffer  = 1 << 20
)

// Entry IDs are 8 hex characters by default, with full UUIDs as Pi's fallback.
var entryIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// SessionIDRE matches Pi's assertValidSessionId rule for header IDs.
var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)

// ValidSessionID reports whether an ID uses Pi's session ID syntax.
func ValidSessionID(id string) bool { return sessionIDRE.MatchString(id) }

// Header is the first JSONL record. It is metadata, not part of the entry tree.
type Header struct {
	Type          string `json:"type"`
	Version       int    `json:"version,omitempty"`
	ID            string `json:"id"`
	Timestamp     string `json:"timestamp"`
	CWD           string `json:"cwd"`
	ParentSession string `json:"parentSession,omitempty"`

	Raw json.RawMessage `json:"-"`
}

// Entry is one session tree entry. Raw holds the exact JSON line.
type Entry struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	ParentID  *string         `json:"parentId"`
	Timestamp string          `json:"timestamp"`
	Message   json.RawMessage `json:"message,omitempty"`

	// Type-specific fields used by projection and helpers.
	ThinkingLevel string          `json:"thinkingLevel,omitempty"`
	Provider      string          `json:"provider,omitempty"`
	ModelID       string          `json:"modelId,omitempty"`
	Summary       string          `json:"summary,omitempty"`
	FirstKeptID   string          `json:"firstKeptEntryId,omitempty"`
	FromID        string          `json:"fromId,omitempty"`
	TargetID      string          `json:"targetId,omitempty"`
	Label         *string         `json:"label,omitempty"`
	Replacement   json.RawMessage `json:"replacement,omitempty"`
	CustomType    string          `json:"customType,omitempty"`
	Raw           json.RawMessage `json:"-"`
}

// Kind values Pi persists for session entries.
const (
	TypeMessage       = "message"
	TypeThinkingLevel = "thinking_level_change"
	TypeModelChange   = "model_change"
	TypeUsage         = "usage"
	TypeCompaction    = "compaction"
	TypeBranchSummary = "branch_summary"
	TypeCustom        = "custom"
	TypeCustomMessage = "custom_message"
	TypeContextEdit   = "context_edit"
	TypeLabel         = "label"
	TypeSessionInfo   = "session_info"
)

// Manager owns one session file. Use the package constructors; the zero value
// is not usable. All methods are safe for concurrent use.
type Manager struct {
	mu sync.Mutex

	path        string
	header      Header
	persist     bool
	readOnly    bool
	flushed     bool
	snapshot    os.FileInfo
	raw         []json.RawMessage // header first, then entries in file order
	entries     []Entry           // file order, header excluded
	byID        map[string]int
	leaf        string // empty means "before the first entry"
	labels      map[string]string
	labelAt     map[string]string
	sessionName string
	nameSet     bool
}

// NewSessionOptions mirrors Pi's NewSessionOptions.
type NewSessionOptions struct {
	ID            string
	ParentSession string
}

func newSessionID() (string, error) {
	// Pi uses UUIDv7. The exact version nibble matters for sorting, not parsing.
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	if _, err := rand.Read(b[6:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(b[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

// newEntryID matches Pi's generateId fallback: the first 8 hex characters of a UUID.
func (m *Manager) newEntryID() (string, error) {
	for {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		id := hex.EncodeToString(b[:4])
		if _, exists := m.byID[id]; !exists {
			return id, nil
		}
	}
}

func nowISO() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// NowMillis returns Pi's message timestamp unit.
func NowMillis() int64 { return time.Now().UnixMilli() }

// Create starts a new persisted session in dir for cwd.
func Create(cwd, dir string, opt ...NewSessionOptions) (*Manager, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("session directory must be absolute")
	}
	m := &Manager{persist: true, byID: map[string]int{}, labels: map[string]string{}, labelAt: map[string]string{}}
	if err := m.reset(cwd, dir, opt...); err != nil {
		return nil, err
	}
	return m, nil
}

// InMemory creates a session that never touches the filesystem.
func InMemory(cwd string, opt ...NewSessionOptions) (*Manager, error) {
	m := &Manager{byID: map[string]int{}, labels: map[string]string{}, labelAt: map[string]string{}}
	if err := m.reset(cwd, "", opt...); err != nil {
		return nil, err
	}
	return m, nil
}

// reset implements Pi's newSession(): a fresh header and an empty tree.
func (m *Manager) reset(cwd, dir string, opt ...NewSessionOptions) error {
	options := NewSessionOptions{}
	if len(opt) > 0 {
		options = opt[0]
	}
	id := options.ID
	if id != "" {
		if !sessionIDRE.MatchString(id) {
			return errors.New("invalid session id")
		}
	} else {
		var err error
		if id, err = newSessionID(); err != nil {
			return err
		}
	}
	ts := nowISO()
	h := Header{Type: "session", Version: Version, ID: id, Timestamp: ts, CWD: cwd, ParentSession: options.ParentSession}
	h.Raw, _ = json.Marshal(h)
	m.header = h
	m.raw = []json.RawMessage{h.Raw}
	m.entries = nil
	m.byID = map[string]int{}
	m.labels = map[string]string{}
	m.labelAt = map[string]string{}
	m.sessionName, m.nameSet = "", false
	m.leaf = ""
	m.flushed = false
	if m.persist && dir != "" {
		m.path = filepath.Join(dir, strings.NewReplacer(":", "-", ".", "-").Replace(ts)+"_"+id+".jsonl")
	}
	return nil
}

// Open loads a writable session and upgrades validated older versions.
func Open(path string) (*Manager, error) { return open(path, true) }

// OpenReadOnly loads a Pi session without changing its file.
func OpenReadOnly(path string) (*Manager, error) { return open(path, false) }

func open(path string, writable bool) (*Manager, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("session path must be absolute")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("session is not a regular file")
	}
	if info.Size() > maxSessionBytes {
		return nil, errors.New("session file exceeds size limit")
	}
	header, raws, err := readSession(path, writable)
	if err != nil {
		return nil, err
	}
	m := &Manager{path: path, persist: writable, readOnly: !writable, flushed: true, header: header, raw: raws, byID: map[string]int{}, labels: map[string]string{}, labelAt: map[string]string{}}
	current, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !sameSessionSnapshot(info, current) {
		return nil, errors.New("session changed while being read")
	}
	m.snapshot = current
	m.buildIndex()
	if header.Version > Version || header.Version < 0 {
		return nil, errors.New("unsupported Pi session version")
	}
	if writable && header.Version >= 2 {
		if err := validateSessionTree(raws[1:]); err != nil {
			return nil, err
		}
	}
	if header.Version < Version {
		if err := m.migrateOlderVersion(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// readSession skips blank lines. Read-only discovery tolerates malformed lines
// like Pi, while writable opens reject damage before changing the file.
func readSession(path string, strict bool) (Header, []json.RawMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return Header{}, nil, err
	}
	defer f.Close()
	var (
		header Header
		found  bool
		raws   []json.RawMessage
		buf    = make([]byte, 0, defaultReadBuffer)
	)
	scanner := bufio.NewScanner(io.LimitReader(f, maxSessionBytes+1))
	scanner.Buffer(buf, maxSessionBytes)
	addLine := func(line []byte) error {
		line = trimSpace(line)
		if len(line) == 0 {
			return nil
		}
		if !json.Valid(line) {
			if strict {
				return errors.New("cannot write a session containing malformed JSON")
			}
			return nil // Pi tolerates malformed lines when reading.
		}
		if !found {
			var h Header
			if json.Unmarshal(line, &h) != nil || h.Type != "session" || h.ID == "" {
				return errors.New("not a Pi session: missing or invalid session header")
			}
			h.Raw = append(json.RawMessage(nil), line...)
			header, found = h, true
			raws = append(raws, h.Raw)
			return nil
		}
		raws = append(raws, append(json.RawMessage(nil), line...))
		return nil
	}
	for scanner.Scan() {
		if err := addLine(scanner.Bytes()); err != nil {
			return Header{}, nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		return Header{}, nil, err
	}
	if !found {
		return Header{}, nil, errors.New("empty or invalid Pi session")
	}
	// Match Pi: v1 may have no version field; validate only the header and parseable JSON.
	for _, raw := range raws[1:] {
		var e struct {
			ID       string  `json:"id"`
			ParentID *string `json:"parentId"`
		}
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		if e.ID != "" && !entryIDRE.MatchString(e.ID) {
			return Header{}, nil, errors.New("invalid entry ID")
		}
		// Parent chains are intentionally not validated here. Pi's tree traversal
		// tolerates orphan entries and treats them as roots in getTree().
	}
	return header, raws, nil
}

func validateSessionTree(raws []json.RawMessage) error {
	seen := make(map[string]bool, len(raws))
	for _, raw := range raws {
		var entry Entry
		if err := json.Unmarshal(raw, &entry); err != nil || entry.ID == "" || entry.Type == "" {
			return errors.New("cannot write a session containing invalid entries")
		}
		if seen[entry.ID] {
			return fmt.Errorf("duplicate session entry ID %q", entry.ID)
		}
		if entry.ParentID != nil && !seen[*entry.ParentID] {
			return fmt.Errorf("invalid parent of session entry %q", entry.ID)
		}
		seen[entry.ID] = true
	}
	return nil
}

func trimSpace(data []byte) []byte {
	start, end := 0, len(data)
	for start < end && (data[start] == ' ' || data[start] == '\t' || data[start] == '\r' || data[start] == '\n') {
		start++
	}
	for end > start && (data[end-1] == ' ' || data[end-1] == '\t' || data[end-1] == '\r' || data[end-1] == '\n') {
		end--
	}
	return data[start:end]
}

// buildIndex mirrors Pi's _buildIndex: last entry wins for duplicate IDs, the
// leaf is the final entry, and labels resolve latest-wins.
func (m *Manager) buildIndex() {
	m.entries = m.entries[:0]
	m.byID = map[string]int{}
	m.labels = map[string]string{}
	m.labelAt = map[string]string{}
	m.leaf = ""
	m.sessionName, m.nameSet = "", false
	for _, raw := range m.raw[1:] {
		var e Entry
		if json.Unmarshal(raw, &e) != nil || e.ID == "" {
			continue
		}
		e.Raw = raw
		if idx, ok := m.byID[e.ID]; ok {
			m.entries[idx] = e
			continue
		}
		m.byID[e.ID] = len(m.entries)
		m.entries = append(m.entries, e)
		m.leaf = e.ID
	}
	for _, e := range m.entries {
		switch e.Type {
		case TypeLabel:
			if e.Label != nil && *e.Label != "" {
				m.labels[e.TargetID] = *e.Label
				m.labelAt[e.TargetID] = e.Timestamp
			} else {
				delete(m.labels, e.TargetID)
				delete(m.labelAt, e.TargetID)
			}
		case TypeSessionInfo:
			var info struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(e.Raw, &info) == nil {
				m.sessionName, m.nameSet = strings.TrimSpace(info.Name), true
			}
		}
	}
}

// Path returns the session file path, or "" for an in-memory session.
func (m *Manager) Path() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.path
}

// Header returns a copy of the session header.
func (m *Manager) Header() Header {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.header
}

// ID returns the session ID.
func (m *Manager) ID() string { return m.Header().ID }

// CWD returns the working directory recorded in the header.
func (m *Manager) CWD() string { return m.Header().CWD }

// Persisted reports whether this session writes to disk.
func (m *Manager) Persisted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.persist
}

// SetPath points a persisted session at a specific file. Used by --session.
func (m *Manager) SetPath(path string) {
	m.mu.Lock()
	m.path = path
	m.mu.Unlock()
}

// LeafID returns the active leaf, or "" when the leaf is before any entry.
func (m *Manager) LeafID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.leaf
}

// Entries returns every entry in file order as raw JSON copies.
func (m *Manager) Entries() []json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]json.RawMessage, len(m.entries))
	for i, e := range m.entries {
		out[i] = append(json.RawMessage(nil), e.Raw...)
	}
	return out
}

// DecodedEntries returns every entry in file order.
func (m *Manager) DecodedEntries() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Entry, len(m.entries))
	copy(out, m.entries)
	return out
}

// Entry looks up one entry by ID.
func (m *Manager) Entry(id string) (Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx, ok := m.byID[id]
	if !ok {
		return Entry{}, false
	}
	return m.entries[idx], true
}

// Label returns the resolved label for an entry.
func (m *Manager) Label(id string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.labels[id]
	return v, ok
}

// Labels returns a copy of all resolved labels.
func (m *Manager) Labels() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.labels))
	for k, v := range m.labels {
		out[k] = v
	}
	return out
}

// SessionName returns the latest session_info name, matching Pi's semantics
// where an empty name explicitly clears the title.
func (m *Manager) SessionName() (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessionName, m.nameSet
}

// Branch moves the leaf to an earlier entry without modifying history.
func (m *Manager) Branch(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.byID[id]; !ok {
		return fmt.Errorf("entry %s not found", id)
	}
	m.leaf = id
	return nil
}

// ResetLeaf moves the leaf before the first entry so the next append is a root.
func (m *Manager) ResetLeaf() {
	m.mu.Lock()
	m.leaf = ""
	m.mu.Unlock()
}

// BranchEntries returns the path from the root to the current leaf as raw JSON.
func (m *Manager) BranchEntries() []json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.branchRawLocked(m.leaf)
}

// BranchEntriesFrom returns the path from the root to id.
func (m *Manager) BranchEntriesFrom(id string) []json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.branchRawLocked(id)
}

func (m *Manager) branchRawLocked(leaf string) []json.RawMessage {
	path := m.branchLocked(leaf)
	out := make([]json.RawMessage, len(path))
	for i, e := range path {
		out[i] = append(json.RawMessage(nil), e.Raw...)
	}
	return out
}

// branchLocked walks parentId links from id to the root, in root-first order.
// A missing parent ends the walk, matching Pi's tolerant traversal.
func (m *Manager) branchLocked(leaf string) []Entry {
	if leaf == "" {
		return nil
	}
	var rev []Entry
	seen := map[string]bool{}
	for id := leaf; id != ""; {
		if seen[id] {
			break
		}
		seen[id] = true
		idx, ok := m.byID[id]
		if !ok {
			break
		}
		e := m.entries[idx]
		rev = append(rev, e)
		if e.ParentID == nil || *e.ParentID == "" {
			break
		}
		id = *e.ParentID
	}
	out := make([]Entry, len(rev))
	for i := range rev {
		out[len(rev)-1-i] = rev[i]
	}
	return out
}

// Branch returns the decoded path from root to the current leaf.
func (m *Manager) ActiveBranch() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.branchLocked(m.leaf)
}

// Append writes one entry as a child of the current leaf and advances the leaf.
// The entry must carry a type, a valid unique ID and a timestamp; parentId is
// forced to the current leaf like Pi's appendXXX helpers.
func (m *Manager) Append(entry map[string]any) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appendNewLocked(entry)
}

func (m *Manager) appendNewLocked(entry map[string]any) (string, error) {
	id, err := m.newEntryID()
	if err != nil {
		return "", err
	}
	entry["id"] = id
	if entry["type"] == TypeCompaction && entry["firstKeptEntryId"] == "" {
		entry["firstKeptEntryId"] = id
	}
	entry["timestamp"] = nowISO()
	if m.leaf == "" {
		entry["parentId"] = nil
	} else {
		entry["parentId"] = m.leaf
	}
	return m.appendLocked(entry)
}

// AppendPreserving appends an entry that already carries id/parentId/timestamp.
// It is used for fixtures, migrations and replayed entries.
func (m *Manager) AppendPreserving(raw json.RawMessage) error {
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	if e.Type == "" || !entryIDRE.MatchString(e.ID) || e.Timestamp == "" {
		return errors.New("invalid session entry")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.byID[e.ID]; exists {
		return errors.New("duplicate session entry id")
	}
	if e.ParentID != nil && *e.ParentID != "" {
		if _, ok := m.byID[*e.ParentID]; !ok {
			return errors.New("unknown parent entry")
		}
	}
	return m.appendRawLocked(append(json.RawMessage(nil), raw...), e)
}

func (m *Manager) appendLocked(entry map[string]any) (string, error) {
	data, err := json.Marshal(entry)
	if err != nil {
		return "", err
	}
	var e Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return "", err
	}
	if e.Type == "" || !entryIDRE.MatchString(e.ID) || e.Timestamp == "" {
		return "", errors.New("invalid session entry")
	}
	if err := m.appendRawLocked(data, e); err != nil {
		return "", err
	}
	return e.ID, nil
}

// appendRawLocked persists first, then updates memory. A failed write must not
// advance the leaf, or later entries would point at a missing parent.
func (m *Manager) appendRawLocked(raw json.RawMessage, e Entry) error {
	if m.readOnly {
		return errors.New("session is read-only")
	}
	if err := m.persistLocked(raw); err != nil {
		return err
	}
	e.Raw = raw
	previous := m.leaf
	m.raw = append(m.raw, raw)
	if idx, ok := m.byID[e.ID]; ok {
		m.entries[idx] = e
	} else {
		m.byID[e.ID] = len(m.entries)
		m.entries = append(m.entries, e)
	}
	m.leaf = e.ID
	switch e.Type {
	case TypeLabel:
		if e.Label != nil && *e.Label != "" {
			m.labels[e.TargetID] = *e.Label
			m.labelAt[e.TargetID] = e.Timestamp
		} else {
			delete(m.labels, e.TargetID)
			delete(m.labelAt, e.TargetID)
		}
	case TypeSessionInfo:
		var info struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &info) == nil {
			m.sessionName, m.nameSet = strings.TrimSpace(info.Name), true
		}
	}
	_ = previous
	return nil
}

// persistLocked mirrors Pi's _persist: a session file is created only once the
// session contains a user or assistant message, so setup-only sessions leave
// no file behind.
func (m *Manager) persistLocked(line json.RawMessage) error {
	if !m.persist || m.path == "" {
		return nil
	}
	if !m.flushed {
		if !m.hasConversationLocked(line) {
			return nil
		}
		return m.publishLocked(line)
	}
	fileWrites.Lock()
	defer fileWrites.Unlock()
	f, err := m.lockCurrentFile(os.O_RDWR | os.O_APPEND)
	if err != nil {
		return err
	}
	defer f.Close()
	data := append(append([]byte(nil), line...), '\n')
	size := m.snapshot.Size()
	if size > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], size-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	if size+int64(len(data)) > maxSessionBytes {
		return errors.New("session file exceeds size limit")
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	m.snapshot, err = f.Stat()
	return err
}

// Some platforms allow a process to reacquire its own advisory lock. Serialize
// these short write sections within Hoshi as well.
var fileWrites sync.Mutex

func (m *Manager) lockCurrentFile(flags int) (*os.File, error) {
	f, err := os.OpenFile(m.path, flags, 0)
	if err != nil {
		return nil, err
	}
	if err := lockSessionFile(f); err != nil {
		f.Close()
		return nil, err
	}
	opened, err := f.Stat()
	if err == nil {
		var current os.FileInfo
		current, err = os.Lstat(m.path)
		if err == nil && (!sameSessionSnapshot(m.snapshot, opened) || !sameSessionSnapshot(opened, current)) {
			err = errors.New("session changed on disk; reopen it before continuing")
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func sameSessionSnapshot(a, b os.FileInfo) bool {
	return a != nil && b.Mode().IsRegular() && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

func (m *Manager) publishLocked(extra json.RawMessage) error {
	if err := os.MkdirAll(filepath.Dir(m.path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(m.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	raws := m.raw
	if len(extra) > 0 {
		raws = append(raws, extra)
	}
	info, err := writeSessionFile(f, raws)
	if err != nil {
		_ = os.Remove(m.path)
		return err
	}
	m.snapshot, m.flushed = info, true
	return nil
}

func writeSessionFile(f *os.File, raws []json.RawMessage) (info os.FileInfo, err error) {
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}()
	var size int64
	w := bufio.NewWriter(f)
	for _, raw := range raws {
		size += int64(len(raw)) + 1
		if size > maxSessionBytes {
			return nil, errors.New("session file exceeds size limit")
		}
		if _, err := w.Write(raw); err != nil {
			return nil, err
		}
		if err := w.WriteByte('\n'); err != nil {
			return nil, err
		}
	}
	if err := w.Flush(); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	return f.Stat()
}

func (m *Manager) hasConversationLocked(extra json.RawMessage) bool {
	check := func(raw json.RawMessage) bool {
		var e Entry
		if json.Unmarshal(raw, &e) != nil || e.Type != TypeMessage {
			return false
		}
		var msg struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(e.Message, &msg) != nil {
			return false
		}
		return msg.Role == "user" || msg.Role == "assistant"
	}
	for _, raw := range m.raw[1:] {
		if check(raw) {
			return true
		}
	}
	return check(extra)
}

// SaveEmpty publishes an explicitly created conversation even before its first message.
func (m *Manager) SaveEmpty() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.persist || m.flushed {
		return nil
	}
	return m.publishLocked(nil)
}

// Flush rewrites the whole file from memory. Used after in-place migrations.
func (m *Manager) Flush() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.persist || m.path == "" || !m.flushed {
		return nil
	}
	return m.rewriteLocked()
}

func (m *Manager) rewriteLocked() error {
	f, err := os.CreateTemp(filepath.Dir(m.path), ".hoshi-session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := writeSessionFile(f, m.raw); err != nil {
		return err
	}
	fileWrites.Lock()
	defer fileWrites.Unlock()
	current, err := m.lockCurrentFile(os.O_RDWR)
	if err != nil {
		return err
	}
	defer current.Close()
	if err := os.Rename(f.Name(), m.path); err != nil {
		return err
	}
	m.snapshot, err = os.Lstat(m.path)
	return err
}
