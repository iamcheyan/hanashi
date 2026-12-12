package session

import (
	"encoding/json"
	"errors"
)

// migrateOlderVersion follows Pi's migrateV1ToV2 and migrateV2ToV3. It mutates
// only the in-memory copy; the caller rewrites the file after the pass succeeds.
func (m *Manager) migrateOlderVersion() error {
	version := m.header.Version
	if version == 0 {
		version = 1
	}
	if version < 1 || version > Version {
		return errors.New("unsupported Pi session version")
	}
	if version >= Version {
		return nil
	}
	if version < 2 {
		prev := ""
		ids := make(map[string]bool)
		for i := range m.raw[1:] {
			raw := m.raw[i+1]
			var entry map[string]json.RawMessage
			if err := json.Unmarshal(raw, &entry); err != nil {
				return err
			}
			id, err := m.newEntryID()
			if err != nil {
				return err
			}
			for ids[id] {
				id, err = m.newEntryID()
				if err != nil {
					return err
				}
			}
			ids[id] = true
			entry["id"], _ = json.Marshal(id)
			if prev == "" {
				entry["parentId"] = json.RawMessage("null")
			} else {
				entry["parentId"], _ = json.Marshal(prev)
			}
			if string(entry["type"]) == `"compaction"` {
				var index int
				if json.Unmarshal(entry["firstKeptEntryIndex"], &index) == nil && index >= 0 && index < len(m.raw) {
					var target map[string]json.RawMessage
					if json.Unmarshal(m.raw[index], &target) == nil {
						entry["firstKeptEntryId"] = target["id"]
					}
				}
				delete(entry, "firstKeptEntryIndex")
			}
			migrated, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			m.raw[i+1] = migrated
			prev = id
		}
		m.header.Version = 2
	}
	if m.header.Version < 3 {
		for i := 1; i < len(m.raw); i++ {
			var entry map[string]json.RawMessage
			if err := json.Unmarshal(m.raw[i], &entry); err != nil {
				return err
			}
			if string(entry["type"]) != `"message"` {
				continue
			}
			var message map[string]json.RawMessage
			if json.Unmarshal(entry["message"], &message) == nil && string(message["role"]) == `"hookMessage"` {
				message["role"] = json.RawMessage(`"custom"`)
				encoded, err := json.Marshal(message)
				if err != nil {
					return err
				}
				entry["message"] = encoded
				raw, err := json.Marshal(entry)
				if err != nil {
					return err
				}
				m.raw[i] = raw
			}
		}
		m.header.Version = 3
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(m.header.Raw, &fields); err != nil {
		return err
	}
	fields["version"], _ = json.Marshal(m.header.Version)
	headerRaw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	m.header.Raw = headerRaw
	m.raw[0] = headerRaw
	m.buildIndex()
	if m.persist {
		if err := validateSessionTree(m.raw[1:]); err != nil {
			return err
		}
		return m.rewriteLocked()
	}
	return nil
}
