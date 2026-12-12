package session

import (
	"encoding/json"
	"errors"
	"sort"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

// AppendMessage appends a message entry as a child of the leaf. Compaction and
// branch summaries are top-level entries in Pi and must use their own helpers.
func (m *Manager) AppendMessage(msg pimsg.Message) (string, error) {
	switch msg.Role {
	case pimsg.RoleSystem, pimsg.RoleUser, pimsg.RoleAssistant, pimsg.RoleToolResult:
		return m.Append(map[string]any{"type": TypeMessage, "message": msg})
	}
	return "", errors.New("appendMessage accepts system, user, assistant or toolResult roles")
}

// AppendCustomMessage persists an extension-style message that participates in
// context. Pi stores it as a custom_message entry rather than a message entry.
func (m *Manager) AppendCustomMessage(customType string, content json.RawMessage, display bool, details json.RawMessage) (string, error) {
	entry := map[string]any{"type": TypeCustomMessage, "customType": customType, "display": display}
	var text string
	if json.Unmarshal(content, &text) == nil {
		entry["content"] = text
	} else {
		var blocks []pimsg.Content
		if err := json.Unmarshal(content, &blocks); err != nil {
			return "", errors.New("custom message content must be a string or content blocks")
		}
		entry["content"] = blocks
	}
	if len(details) > 0 {
		entry["details"] = details
	}
	return m.Append(entry)
}

// AppendThinkingLevelChange records a thinking level change.
func (m *Manager) AppendThinkingLevelChange(level string) (string, error) {
	return m.Append(map[string]any{"type": TypeThinkingLevel, "thinkingLevel": level})
}

// AppendModelChange records a model switch.
func (m *Manager) AppendModelChange(provider, modelID string) (string, error) {
	return m.Append(map[string]any{"type": TypeModelChange, "provider": provider, "modelId": modelID})
}

// AppendUsage records model-attributed usage that is not part of context.
func (m *Manager) AppendUsage(kind, provider, model string, usage pimsg.Usage, note string) (string, error) {
	entry := map[string]any{"type": TypeUsage, "kind": kind, "provider": provider, "model": model, "usage": usage}
	if note != "" {
		entry["note"] = note
	}
	return m.Append(entry)
}

// AppendCompaction records a compaction summary. firstKeptEntryId is required;
// pass "" to retain nothing, which stores the compaction's own ID like Pi.
func (m *Manager) AppendCompaction(summary, firstKeptID string, tokensBefore int, details json.RawMessage, usage *pimsg.Usage, fromHook bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if firstKeptID != "" {
		if _, ok := m.byID[firstKeptID]; !ok {
			return "", errors.New("firstKeptEntryId not found")
		}
	}
	system := pimsg.CurrentSystemMessage(m.projectLocked(m.leaf).Messages)
	entry := map[string]any{"type": TypeCompaction, "summary": summary, "tokensBefore": tokensBefore, "firstKeptEntryId": firstKeptID}
	if system != nil {
		entry["systemMessage"] = system
	}
	if len(details) > 0 {
		entry["details"] = details
	}
	if usage != nil {
		entry["usage"] = usage
	}
	if fromHook {
		entry["fromHook"] = true
	}
	return m.appendNewLocked(entry)
}

// AppendBranchSummary records the summary of an abandoned branch and moves the
// leaf to branchFromID, matching Pi's branchWithSummary.
func (m *Manager) AppendBranchSummary(branchFromID, summary string, details json.RawMessage, usage *pimsg.Usage, fromHook bool) (string, error) {
	m.mu.Lock()
	if branchFromID != "" {
		if _, ok := m.byID[branchFromID]; !ok {
			m.mu.Unlock()
			return "", errors.New("branch entry not found")
		}
	}
	previous := m.leaf
	from := previous
	if from == "" {
		from = "root"
	}
	m.leaf = branchFromID
	entry := map[string]any{"type": TypeBranchSummary, "fromId": from, "summary": summary}
	if len(details) > 0 {
		entry["details"] = details
	}
	if usage != nil {
		entry["usage"] = usage
	}
	if fromHook {
		entry["fromHook"] = true
	}
	id, err := m.appendNewLocked(entry)
	if err != nil {
		m.leaf = previous
	}
	m.mu.Unlock()
	return id, err
}

// AppendCustom stores extension state that does not participate in context.
func (m *Manager) AppendCustom(customType string, data any) (string, error) {
	entry := map[string]any{"type": TypeCustom, "customType": customType}
	if data != nil {
		entry["data"] = data
	}
	return m.Append(entry)
}

// AppendSessionInfo records the display name. Pi sanitizes line breaks.
func (m *Manager) AppendSessionInfo(name string) (string, error) {
	name = sanitizeName(name)
	return m.Append(map[string]any{"type": TypeSessionInfo, "name": name})
}

// AppendLabel sets or clears a label for an earlier entry.
func (m *Manager) AppendLabel(targetID string, label string) (string, error) {
	m.mu.Lock()
	_, ok := m.byID[targetID]
	m.mu.Unlock()
	if !ok {
		return "", errors.New("label target not found")
	}
	if label == "" {
		return m.Append(map[string]any{"type": TypeLabel, "targetId": targetID, "label": nil})
	}
	return m.Append(map[string]any{"type": TypeLabel, "targetId": targetID, "label": label})
}

// AppendContextEdit appends a branch-local edit of an earlier model-visible
// entry. A nil replacement omits the target from context.
func (m *Manager) AppendContextEdit(targetID string, replacement json.RawMessage) (string, error) {
	m.mu.Lock()
	idx, ok := m.byID[targetID]
	if !ok {
		m.mu.Unlock()
		return "", errors.New("context edit target not found")
	}
	target := m.entries[idx]
	onBranch := false
	for _, e := range m.branchLocked(m.leaf) {
		if e.ID == targetID {
			onBranch = true
			break
		}
	}
	m.mu.Unlock()
	if !onBranch {
		return "", errors.New("context edit target is not on the active branch")
	}
	editable := target.Type == TypeCustomMessage
	if target.Type == TypeMessage {
		var msg struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(target.Message, &msg) == nil {
			switch msg.Role {
			case pimsg.RoleUser, pimsg.RoleAssistant, pimsg.RoleToolResult:
				editable = true
			}
		}
	}
	if !editable {
		return "", errors.New("target does not contribute editable model content")
	}
	entry := map[string]any{"type": TypeContextEdit, "targetId": targetID}
	if len(replacement) == 0 || string(replacement) == "null" {
		entry["replacement"] = nil
	} else {
		var obj struct {
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(replacement, &obj); err != nil || len(obj.Content) == 0 {
			return "", errors.New("context edit replacement must be null or contain string/array content")
		}
		entry["replacement"] = obj
	}
	return m.Append(entry)
}

// TreeNode is Pi's SessionTreeNode.
type TreeNode struct {
	Entry    Entry
	Children []*TreeNode
	Label    string
	LabelAt  string
}

// Tree returns the tree roots with children sorted oldest-first.
func (m *Manager) Tree() []*TreeNode {
	m.mu.Lock()
	defer m.mu.Unlock()
	nodes := make(map[string]*TreeNode, len(m.entries))
	roots := make([]*TreeNode, 0, 1)
	for _, e := range m.entries {
		node := &TreeNode{Entry: e, Label: m.labels[e.ID], LabelAt: m.labelAt[e.ID]}
		nodes[e.ID] = node
	}
	for _, e := range m.entries {
		node := nodes[e.ID]
		if e.ParentID == nil || *e.ParentID == "" || *e.ParentID == e.ID {
			roots = append(roots, node)
			continue
		}
		if parent, ok := nodes[*e.ParentID]; ok {
			parent.Children = append(parent.Children, node)
		} else {
			roots = append(roots, node)
		}
	}
	stack := append([]*TreeNode(nil), roots...)
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		sort.SliceStable(node.Children, func(i, j int) bool {
			return timestampLess(node.Children[i].Entry.Timestamp, node.Children[j].Entry.Timestamp)
		})
		stack = append(stack, node.Children...)
	}
	return roots
}

func timestampLess(a, b string) bool {
	if a == b {
		return false
	}
	if a == "" {
		return true
	}
	if b == "" {
		return false
	}
	return a < b
}

func sanitizeName(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		if r == '\r' || r == '\n' {
			out = append(out, ' ')
			continue
		}
		out = append(out, r)
	}
	return stringsTrim(string(out))
}

func stringsTrim(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return s[start:end]
}
