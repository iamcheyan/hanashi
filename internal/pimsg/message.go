// Package pimsg models Pi Coding Agent's AgentMessage values and content blocks.
//
// The definitions follow packages/ai/src/types.ts, packages/agent/src/types.ts
// and packages/coding-agent/src/core/messages.ts at Pi commit 902cd683, and the
// published docs docs/message-types.md. Values are kept as decoded structures so
// they can be persisted, projected and converted to provider wire messages.
package pimsg

import "encoding/json"

// Content block kinds.
const (
	BlockText     = "text"
	BlockImage    = "image"
	BlockThinking = "thinking"
	BlockToolCall = "toolCall"
)

// Content is one Pi content block. Only the fields belonging to Type are used;
// provider-specific signature fields are opaque and preserved verbatim.
type Content struct {
	Type string `json:"type"`

	// text
	Text          string `json:"text,omitempty"`
	TextSignature string `json:"textSignature,omitempty"`

	// image
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`

	// thinking
	Thinking          string `json:"thinking,omitempty"`
	ThinkingSignature string `json:"thinkingSignature,omitempty"`
	Redacted          bool   `json:"redacted,omitempty"`

	// toolCall
	ID               string          `json:"id,omitempty"`
	Name             string          `json:"name,omitempty"`
	Arguments        json.RawMessage `json:"arguments,omitempty"`
	ThoughtSignature string          `json:"thoughtSignature,omitempty"`
	Namespace        string          `json:"namespace,omitempty"`
}

// Usage mirrors Pi's token accounting. Reasoning is included in Output.
type Usage struct {
	Input        int  `json:"input"`
	Output       int  `json:"output"`
	CacheRead    int  `json:"cacheRead"`
	CacheWrite   int  `json:"cacheWrite"`
	CacheWrite1h int  `json:"cacheWrite1h,omitempty"`
	Reasoning    int  `json:"reasoning,omitempty"`
	TotalTokens  int  `json:"totalTokens"`
	Cost         Cost `json:"cost"`
}

// Cost carries the provider cost estimate Pi persists with usage.
type Cost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Total      float64 `json:"total"`
}

// Message is one Pi AgentMessage. Content is either a string or []Content for
// the roles that allow both, matching Pi's union.
type Message struct {
	Role string `json:"role"`

	// Content is decoded lazily: it is a string for plain text messages and a
	// block array otherwise. Use ContentString/ContentBlocks to read it.
	Content json.RawMessage `json:"content,omitempty"`

	// system
	Sections     Sections        `json:"sections,omitempty"`
	ToolsAdded   []Tool          `json:"toolsAdded,omitempty"`
	ToolsRemoved []ToolReference `json:"toolsRemoved,omitempty"`

	// user/assistant/toolResult/custom timestamps are Unix milliseconds.
	Timestamp int64 `json:"timestamp,omitempty"`

	// assistant
	API                   string `json:"api,omitempty"`
	Provider              string `json:"provider,omitempty"`
	Model                 string `json:"model,omitempty"`
	ResponseModel         string `json:"responseModel,omitempty"`
	ResponseID            string `json:"responseId,omitempty"`
	ProviderThinkingLevel string `json:"providerThinkingLevel,omitempty"`
	ThinkingLevel         string `json:"thinkingLevel,omitempty"`
	Usage                 *Usage `json:"usage,omitempty"`
	StopReason            string `json:"stopReason,omitempty"`
	ErrorMessage          string `json:"errorMessage,omitempty"`
	RawStopReason         string `json:"rawStopReason,omitempty"`
	EndTurn               *bool  `json:"endTurn,omitempty"`

	// toolResult
	ToolCallID string          `json:"toolCallId,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	Details    json.RawMessage `json:"details,omitempty"`
	IsError    bool            `json:"isError,omitempty"`

	// custom
	CustomType string `json:"customType,omitempty"`
	Display    *bool  `json:"display,omitempty"`

	// bashExecution
	Command            string `json:"command,omitempty"`
	Output             string `json:"output,omitempty"`
	ExitCode           *int   `json:"exitCode,omitempty"`
	Cancelled          bool   `json:"cancelled,omitempty"`
	Truncated          bool   `json:"truncated,omitempty"`
	FullOutputError    string `json:"fullOutputError,omitempty"`
	FullOutputPath     string `json:"fullOutputPath,omitempty"`
	ExcludeFromContext *bool  `json:"excludeFromContext,omitempty"`

	// branchSummary / compactionSummary
	Summary      string `json:"summary,omitempty"`
	FromID       string `json:"fromId,omitempty"`
	TokensBefore int    `json:"tokensBefore,omitempty"`
}

// Tool declares a tool in a system message per Pi's Tool type.
type Tool struct {
	Name                string          `json:"name"`
	Description         string          `json:"description,omitempty"`
	Parameters          json.RawMessage `json:"parameters,omitempty"`
	ConstrainedSampling json.RawMessage `json:"constrainedSampling,omitempty"`
}

// ToolReference names a tool removed by a system message patch.
type ToolReference struct {
	Name string `json:"name"`
}

// Role constants.
const (
	RoleSystem            = "system"
	RoleUser              = "user"
	RoleAssistant         = "assistant"
	RoleToolResult        = "toolResult"
	RoleCustom            = "custom"
	RoleBashExecution     = "bashExecution"
	RoleBranchSummary     = "branchSummary"
	RoleCompactionSummary = "compactionSummary"
)

// StopReason values Pi persists for terminal responses.
const (
	StopStop     = "stop"
	StopLength   = "length"
	StopToolUse  = "toolUse"
	StopError    = "error"
	StopAborted  = "aborted"
	StopDeferred = "deferred"
	StopPending  = "pending"
)

// ContentBlocks decodes the message content as Pi content blocks. String
// content yields a single text block; absent content yields no blocks.
func (m Message) ContentBlocks() []Content {
	if len(m.Content) == 0 {
		return nil
	}
	if blocks, ok := decodeBlocks(m.Content); ok {
		return blocks
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return []Content{{Type: BlockText, Text: text}}
	}
	return nil
}

// ContentString returns content as plain text, joining text blocks.
func (m Message) ContentString() string {
	if len(m.Content) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return text
	}
	var out []byte
	for _, block := range m.ContentBlocks() {
		if block.Type == BlockText && block.Text != "" {
			if len(out) > 0 {
				out = append(out, ' ')
			}
			out = append(out, block.Text...)
		}
	}
	return string(out)
}

// SetContentText stores string content, matching Pi's plain-text form.
func (m *Message) SetContentText(text string) {
	m.Content, _ = json.Marshal(text)
}

// SetContentBlocks stores a block array.
func (m *Message) SetContentBlocks(blocks []Content) {
	if blocks == nil {
		blocks = []Content{}
	}
	m.Content, _ = json.Marshal(blocks)
}

func decodeBlocks(raw json.RawMessage) ([]Content, bool) {
	var blocks []Content
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, false
	}
	return blocks, true
}

// ToolCalls returns the toolCall blocks of an assistant message.
func (m Message) ToolCalls() []Content {
	var calls []Content
	for _, block := range m.ContentBlocks() {
		if block.Type == BlockToolCall {
			calls = append(calls, block)
		}
	}
	return calls
}

// Text renders a message for display, including custom and summary roles.
func (m Message) Text() string {
	switch m.Role {
	case RoleCompactionSummary:
		return m.Summary
	case RoleBranchSummary:
		return m.Summary
	case RoleBashExecution:
		return m.Output
	}
	return m.ContentString()
}

// UserMessage builds a user message with Unix-millisecond timestamp.
func UserMessage(text string, images []Content, at int64) Message {
	if len(images) == 0 {
		msg := Message{Role: RoleUser, Timestamp: at}
		msg.SetContentText(text)
		return msg
	}
	blocks := make([]Content, 0, len(images)+1)
	if text != "" {
		blocks = append(blocks, Content{Type: BlockText, Text: text})
	}
	blocks = append(blocks, images...)
	msg := Message{Role: RoleUser, Timestamp: at}
	msg.SetContentBlocks(blocks)
	return msg
}
