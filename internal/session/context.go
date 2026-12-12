package session

import (
	"encoding/json"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

// ContextState is Pi's SessionContext settings projection.
type ContextState struct {
	ThinkingLevel string
	// Model is nil when the active path never selected a model.
	Model *ModelRef
}

// ModelRef names the provider and model selected on the active path.
type ModelRef struct {
	Provider string
	ModelID  string
}

// Projection is Pi's SessionProjection: every selected entry with the messages
// it contributes, plus branch-local settings.
type Projection struct {
	Entries       []ProjectedEntry
	Messages      []pimsg.Message
	ThinkingLevel string
	Model         *ModelRef
}

// ProjectedEntry pairs a source entry with the model-visible messages it
// contributes after context edits are applied.
type ProjectedEntry struct {
	Entry    Entry
	Messages []pimsg.Message
}

// ContextEntries returns the compaction-aware entry list for the active leaf.
func (m *Manager) ContextEntries() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.contextEntriesLocked()
}

// ContextEntriesFrom returns the compaction-aware entry list for a leaf.
func (m *Manager) ContextEntriesFrom(leafID string) []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return contextEntries(m.branchLocked(leafID))
}

func (m *Manager) contextEntriesLocked() []Entry { return contextEntries(m.branchLocked(m.leaf)) }

// contextEntries implements Pi's buildContextEntries: keep the latest
// compaction first, then the retained range from firstKeptEntryId, then
// everything after the compaction.
func contextEntries(path []Entry) []Entry {
	compactionIdx := -1
	for i, e := range path {
		if e.Type == TypeCompaction {
			compactionIdx = i
		}
	}
	if compactionIdx < 0 {
		return path
	}
	compaction := path[compactionIdx]
	out := make([]Entry, 0, len(path))
	out = append(out, compaction)
	found := false
	for i := 0; i < compactionIdx; i++ {
		e := path[i]
		if e.ID == compaction.FirstKeptID {
			found = true
		}
		if !found {
			continue
		}
		if e.Type == TypeMessage && entryMessageRole(e) == pimsg.RoleSystem {
			continue // folded into the compaction checkpoint
		}
		out = append(out, e)
	}
	out = append(out, path[compactionIdx+1:]...)
	return out
}

func entryMessageRole(e Entry) string {
	var msg struct {
		Role string `json:"role"`
	}
	if len(e.Message) == 0 {
		return ""
	}
	if json.Unmarshal(e.Message, &msg) != nil {
		return ""
	}
	return msg.Role
}

// contextSettings mirrors Pi's getSessionContextSettings over the full path.
func contextSettings(path []Entry) ContextState {
	state := ContextState{ThinkingLevel: "off"}
	for _, e := range path {
		switch e.Type {
		case TypeThinkingLevel:
			if e.ThinkingLevel != "" {
				state.ThinkingLevel = e.ThinkingLevel
			}
		case TypeModelChange:
			state.Model = &ModelRef{Provider: e.Provider, ModelID: e.ModelID}
		case TypeMessage:
			var msg struct {
				Role     string `json:"role"`
				Provider string `json:"provider"`
				Model    string `json:"model"`
			}
			if json.Unmarshal(e.Message, &msg) == nil && msg.Role == pimsg.RoleAssistant {
				state.Model = &ModelRef{Provider: msg.Provider, ModelID: msg.Model}
			}
		}
	}
	return state
}

// ContextState returns the thinking level and model selected on the leaf path.
func (m *Manager) ContextState() ContextState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return contextSettings(m.branchLocked(m.leaf))
}

// ContextStateFrom returns the settings for a specific leaf.
func (m *Manager) ContextStateFrom(leafID string) ContextState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return contextSettings(m.branchLocked(leafID))
}

// Project builds the provenance-preserving model context for the active leaf.
func (m *Manager) Project() Projection {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.projectLocked(m.leaf)
}

// ProjectFrom builds the projection for a specific leaf.
func (m *Manager) ProjectFrom(leafID string) Projection {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.projectLocked(leafID)
}

func (m *Manager) projectLocked(leafID string) Projection {
	path := m.branchLocked(leafID)
	state := contextSettings(path)
	contextEntries := contextEntries(path)

	edits := map[string]Entry{}
	for _, e := range contextEntries {
		if e.Type == TypeContextEdit {
			edits[e.TargetID] = e
		}
	}
	projection := Projection{ThinkingLevel: state.ThinkingLevel, Model: state.Model}
	for i, e := range contextEntries {
		var messages []pimsg.Message
		// An older compaction can be retained inside a newer compaction's kept
		// range; only the newest (first) one contributes a checkpoint.
		if e.Type != TypeCompaction || i == 0 {
			messages = projectEntry(e, edits[e.ID])
		}
		projection.Entries = append(projection.Entries, ProjectedEntry{Entry: e, Messages: messages})
		projection.Messages = append(projection.Messages, messages...)
	}
	return projection
}

// projectEntry converts one entry to messages and applies its latest edit.
func projectEntry(e Entry, edit Entry) []pimsg.Message {
	messages := entryMessages(e)
	if edit.Type != TypeContextEdit {
		return messages
	}
	var replacement struct {
		Content json.RawMessage `json:"content"`
	}
	// Pi serializes a null replacement as JSON null.
	if len(edit.Replacement) == 0 || string(edit.Replacement) == "null" {
		return nil
	}
	if err := json.Unmarshal(edit.Replacement, &replacement); err != nil {
		return messages
	}
	out := make([]pimsg.Message, len(messages))
	for i, msg := range messages {
		switch msg.Role {
		case pimsg.RoleUser, pimsg.RoleAssistant, pimsg.RoleToolResult, pimsg.RoleCustom:
			// Assistant and toolResult require block content in Pi.
			if msg.Role == pimsg.RoleAssistant || msg.Role == pimsg.RoleToolResult {
				var text string
				if json.Unmarshal(replacement.Content, &text) == nil {
					msg.SetContentBlocks([]pimsg.Content{{Type: pimsg.BlockText, Text: text}})
				} else {
					msg.Content = replacement.Content
				}
			} else {
				msg.Content = replacement.Content
			}
		}
		out[i] = msg
	}
	return out
}

// entryMessages mirrors Pi's sessionEntryToContextMessages.
func entryMessages(e Entry) []pimsg.Message {
	switch e.Type {
	case TypeMessage:
		var msg map[string]json.RawMessage
		if len(e.Message) == 0 || json.Unmarshal(e.Message, &msg) != nil {
			return nil
		}
		decoded := decodeMessage(e.Message)
		var role string
		_ = json.Unmarshal(msg["role"], &role)
		// Pi tolerates sessions parsed without validation.
		if role == pimsg.RoleSystem && decoded.Content == nil {
			decoded.SetContentText("")
		}
		if (role == pimsg.RoleUser || role == pimsg.RoleAssistant || role == pimsg.RoleToolResult) && decoded.Content == nil {
			decoded.SetContentBlocks(nil)
		}
		return []pimsg.Message{decoded}
	case TypeCustomMessage:
		var custom struct {
			CustomType string          `json:"customType"`
			Content    json.RawMessage `json:"content"`
			Display    *bool           `json:"display"`
			Details    json.RawMessage `json:"details"`
		}
		if json.Unmarshal(e.Raw, &custom) != nil {
			return nil
		}
		msg := pimsg.Message{Role: pimsg.RoleCustom, CustomType: custom.CustomType, Display: custom.Display, Details: custom.Details}
		if len(custom.Content) == 0 {
			msg.SetContentBlocks(nil)
		} else {
			msg.Content = custom.Content
		}
		if ts, ok := entryTimestampMillis(e); ok {
			msg.Timestamp = ts
		}
		return []pimsg.Message{msg}
	case TypeBranchSummary:
		if e.Summary == "" {
			return nil
		}
		msg := pimsg.Message{Role: pimsg.RoleBranchSummary, Summary: e.Summary, FromID: e.FromID}
		if ts, ok := entryTimestampMillis(e); ok {
			msg.Timestamp = ts
		}
		return []pimsg.Message{msg}
	case TypeCompaction:
		var detail struct {
			SystemMessage json.RawMessage `json:"systemMessage"`
			TokensBefore  int             `json:"tokensBefore"`
		}
		_ = json.Unmarshal(e.Raw, &detail)
		summary := pimsg.Message{Role: pimsg.RoleCompactionSummary, Summary: e.Summary, TokensBefore: detail.TokensBefore}
		if ts, ok := entryTimestampMillis(e); ok {
			summary.Timestamp = ts
		}
		if len(detail.SystemMessage) == 0 {
			return []pimsg.Message{summary}
		}
		return []pimsg.Message{decodeMessage(detail.SystemMessage), summary}
	}
	return nil
}

func decodeMessage(raw json.RawMessage) pimsg.Message {
	var msg pimsg.Message
	_ = json.Unmarshal(raw, &msg)
	return msg
}

// entryTimestampMillis parses the entry's ISO timestamp like Pi's
// new Date(entry.timestamp).getTime().
func entryTimestampMillis(e Entry) (int64, bool) {
	if e.Timestamp == "" {
		return 0, false
	}
	t, err := parseISOTime(e.Timestamp)
	if err != nil {
		return 0, false
	}
	return t, true
}
