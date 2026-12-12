package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// AppendEntry is a compatibility alias for Pi-style raw entry append in tests
// and importers. It appends a newly generated id/parent/timestamp around the
// supplied type-specific fields.
func (m *Manager) AppendEntry(entry map[string]any) (string, error) { return m.Append(entry) }

// ForkFrom copies the complete source JSONL file into a new session with a new
// header, target cwd and parentSession. This is Pi's --fork semantics.
func ForkFrom(sourcePath, targetCWD, targetDir string, opt ...NewSessionOptions) (*Manager, error) {
	source, err := OpenReadOnly(sourcePath)
	if err != nil {
		return nil, err
	}
	source.mu.Lock()
	raws := make([]json.RawMessage, len(source.raw))
	for i, raw := range source.raw {
		raws[i] = append(json.RawMessage(nil), raw...)
	}
	source.mu.Unlock()
	if err := validateSessionTree(raws[1:]); err != nil {
		return nil, err
	}
	options := NewSessionOptions{}
	if len(opt) > 0 {
		options = opt[0]
	}
	id := options.ID
	if id != "" && !sessionIDRE.MatchString(id) {
		return nil, errors.New("invalid session id")
	}
	if id == "" {
		id, err = newSessionID()
		if err != nil {
			return nil, err
		}
	}
	ts := nowISO()
	header := Header{Type: "session", Version: Version, ID: id, Timestamp: ts, CWD: targetCWD, ParentSession: sourcePath}
	if options.ParentSession != "" {
		header.ParentSession = options.ParentSession
	}
	headerRaw, _ := json.Marshal(header)
	raws[0] = headerRaw
	if err := os.MkdirAll(targetDir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(targetDir, stringsReplaceTime(ts)+"_"+id+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if _, err := writeSessionFile(f, raws); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return Open(path)
}

// Fork copies the full source session into the target cwd's session directory.
func Fork(sourcePath, targetCWD, targetDir string) (*Manager, error) {
	return ForkFrom(sourcePath, targetCWD, targetDir)
}

// CreateBranchedSession creates a new file containing only the active path to
// leafID. It is Pi's /fork and /clone file extraction semantics.
func (m *Manager) CreateBranchedSession(leafID, targetDir, targetCWD string) (*Manager, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	branch := m.branchLocked(leafID)
	if leafID != "" && len(branch) == 0 {
		return nil, errors.New("entry not found")
	}
	if targetCWD == "" {
		targetCWD = m.header.CWD
	}
	options := NewSessionOptions{ParentSession: m.path}
	var fork *Manager
	var err error
	if targetDir == "" {
		fork, err = InMemory(targetCWD, options)
	} else {
		fork, err = Create(targetCWD, targetDir, options)
	}
	if err != nil || len(branch) == 0 {
		return fork, err
	}
	var parent *string
	var pendingLabels []string
	replacements := make(map[string]string)
	for _, entry := range branch {
		if entry.Type == TypeLabel {
			pendingLabels = append(pendingLabels, entry.ID)
			continue
		}
		for _, id := range pendingLabels {
			replacements[id] = entry.ID
		}
		pendingLabels = pendingLabels[:0]
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry.Raw, &fields); err != nil {
			return nil, err
		}
		fields["parentId"], _ = json.Marshal(parent)
		if replacement := replacements[entry.FirstKeptID]; entry.Type == TypeCompaction && replacement != "" {
			fields["firstKeptEntryId"], _ = json.Marshal(replacement)
		}
		line, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		fork.raw = append(fork.raw, line)
		id := entry.ID
		parent = &id
	}
	fork.buildIndex()
	for _, entry := range branch {
		label, ok := m.labels[entry.ID]
		if !ok || entry.Type == TypeLabel {
			continue
		}
		id, err := fork.newEntryID()
		if err != nil {
			return nil, err
		}
		line, err := json.Marshal(map[string]any{
			"type": TypeLabel, "id": id, "parentId": parent, "timestamp": m.labelAt[entry.ID],
			"targetId": entry.ID, "label": label,
		})
		if err != nil {
			return nil, err
		}
		fork.raw = append(fork.raw, line)
		fork.byID[id] = len(fork.raw) - 2
		parent = &id
	}
	fork.buildIndex()
	if fork.persist {
		if err := fork.publishLocked(nil); err != nil {
			return nil, err
		}
	}
	return fork, nil
}

func stringsReplaceTime(value string) string {
	r := string(value)
	for _, c := range []string{":", "."} {
		for {
			i := len(r)
			for j := 0; j < len(r); j++ {
				if string(r[j]) == c {
					i = j
					break
				}
			}
			if i == len(r) {
				break
			}
			r = r[:i] + "-" + r[i+1:]
		}
	}
	return r
}
