package pimsg

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type Section struct {
	Name string
	Text *string
}

// Sections preserves the order of Pi's named system prompt sections.
type Sections []Section

func (s *Sections) UnmarshalJSON(data []byte) error {
	*s = nil
	if bytes.Equal(data, []byte("null")) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return errors.New("expected system sections object")
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		var text *string
		if err := decoder.Decode(&text); err != nil {
			return err
		}
		*s = append(*s, Section{Name: key.(string), Text: text})
	}
	_, err := decoder.Token()
	return err
}

func (s Sections) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, section := range s {
		if i > 0 {
			out.WriteByte(',')
		}
		name, _ := json.Marshal(section.Name)
		text, _ := json.Marshal(section.Text)
		out.Write(name)
		out.WriteByte(':')
		out.Write(text)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// CurrentSystemMessage folds the active transcript's system updates.
func CurrentSystemMessage(messages []Message) *Message {
	var system *Message
	var content []string
	for _, message := range messages {
		if message.Role != RoleSystem {
			continue
		}
		if system == nil {
			system = &Message{Role: RoleSystem, Timestamp: message.Timestamp}
		}
		if text := systemContentText(message); text != "" {
			content = append(content, text)
		}
		for _, section := range message.Sections {
			index := slices.IndexFunc(system.Sections, func(s Section) bool { return s.Name == section.Name })
			switch {
			case section.Text == nil && index >= 0:
				system.Sections = slices.Delete(system.Sections, index, index+1)
			case section.Text != nil && index >= 0:
				system.Sections[index] = section
			case section.Text != nil:
				system.Sections = append(system.Sections, section)
			}
		}
		for _, tool := range message.ToolsRemoved {
			system.ToolsAdded = slices.DeleteFunc(system.ToolsAdded, func(t Tool) bool { return t.Name == tool.Name })
		}
		for _, tool := range message.ToolsAdded {
			index := slices.IndexFunc(system.ToolsAdded, func(t Tool) bool { return t.Name == tool.Name })
			if index < 0 {
				system.ToolsAdded = append(system.ToolsAdded, tool)
			} else {
				system.ToolsAdded[index] = tool
			}
		}
	}
	if system != nil {
		system.SetContentText(strings.Join(content, "\n\n"))
	}
	return system
}

func systemContentText(message Message) string {
	var parts []string
	for _, block := range message.ContentBlocks() {
		if block.Type == BlockText {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// SystemPrompt renders a complete system message for APIs with a single prompt.
func (m Message) SystemPrompt() string {
	parts := []string{systemContentText(m)}
	for _, section := range m.Sections {
		if section.Text != nil {
			parts = append(parts, *section.Text)
		}
	}
	parts = slices.DeleteFunc(parts, func(part string) bool { return part == "" })
	return strings.Join(parts, "\n\n")
}
