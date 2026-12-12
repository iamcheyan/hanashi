// Package chat sends conversational requests to model services.
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

// Image is a prepared inline attachment. Only Data and Format go on the wire.
type Image struct {
	Data          []byte
	Format        string
	Width, Height int
	Name          string
}

type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
	// CacheReadTokens and CacheWriteTokens follow pi's usage split.
	// PromptIncludesCache is set when InputTokens already contains the cache
	// counters, as in OpenAI prompt_tokens. Bedrock reports them separately.
	CacheReadTokens     int
	CacheWriteTokens    int
	CacheWrite1hTokens  int
	PromptIncludesCache bool
}

// UncachedInput is the footer "↑" count: prompt tokens minus cache when the
// provider's input total already includes those cache tokens.
func (u Usage) UncachedInput() int {
	if !u.PromptIncludesCache {
		return max(0, u.InputTokens)
	}
	n := u.InputTokens - u.CacheReadTokens - u.CacheWriteTokens
	if n < 0 {
		return 0
	}
	return n
}

// ContextTokens is pi's calculateContextTokens: uncached input, output, and
// both cache counters. Providers that fold cache into the prompt are split first.
func (u Usage) ContextTokens() int {
	return u.UncachedInput() + max(0, u.OutputTokens) + max(0, u.CacheReadTokens) + max(0, u.CacheWriteTokens)
}

// Pair is a complete user/assistant turn. History is ordered oldest first.
type Pair struct{ User, Assistant string }

type ToolDefinition struct {
	Name, Description string
	Sequential        bool
	Parameters        map[string]any
}

type ToolCall struct {
	ID, Name, Arguments string
}

type ToolOutput struct {
	Text    string
	Images  []Image
	Details json.RawMessage
	Preview string // Terminal display only.
}

type ToolHandler func(context.Context, ToolCall) (string, error)
type ToolRichHandler func(context.Context, ToolCall) (ToolOutput, error)
type ToolRichHandlerWithUpdates func(context.Context, ToolCall, func(ToolOutput)) (ToolOutput, error)

type Prompt struct {
	Text   string
	Images []Image
}

type ToolTurn struct {
	AssistantBlocks []pimsg.Content
	ResultErrors    map[string]bool
	Text            string
	Calls           []ToolCall
	Results         map[string]string
	ResultImages    map[string][]Image
	Following       []Prompt
}

type Request struct {
	BlockImages         bool
	ImageUnsupported    bool
	Model, Text, System string
	History             []Pair
	Context             []pimsg.Message
	Provider, API       string
	OnMessage           func(pimsg.Message) error
	// ProjectContext returns committed messages, including the current prompt.
	ProjectContext  func() []pimsg.Message
	PrepareNextTurn func(context.Context) error
	BeforeSettle    func(context.Context) error
	RecoverContext  func(context.Context, Result, int) (bool, error)
	OnContextRetry  func() error
	Images          []Image
	Tools           []ToolDefinition
	// ToolFallbackSystem is used only when an endpoint explicitly rejects tool calling.
	ToolFallbackSystem string
	ToolChoice         string
	// SerialTools preserves the model's call order when tools can mutate state.
	SerialTools                bool
	ToolHandler                ToolHandler
	ToolRichHandler            ToolRichHandler
	ToolRichHandlerWithUpdates ToolRichHandlerWithUpdates
	Steering                   func() []Prompt
	FollowUp                   func() []Prompt
	OnPrompts                  func(Result, []Prompt)
	Retry                      *RetryPolicy
	// PreserveStream skips retry if text from an attempt has already been sent to an append-only output.
	PreserveStream  bool
	OnRetry         func(attempt, limit int, delay time.Duration) error
	InitialSteering []Prompt
	OnToolCall      func(ToolCall)
	OnToolResult    func(ToolCall, time.Duration, ToolOutput, error)
	OnToolUpdate    func(ToolCall, ToolOutput)
	ToolTurns       []ToolTurn
	MaxOutput       int
	Thinking        Thinking
}

func (r Request) hasToolHandler() bool {
	return r.ToolHandler != nil || r.ToolRichHandler != nil || r.ToolRichHandlerWithUpdates != nil
}

// Result retains text and any valid usage even if the request fails.
type Result struct {
	AssistantBlocks []pimsg.Content
	Text            string
	Usage           *Usage
	StopReason      string
	Err             error
	ToolCalls       []ToolCall
	ToolTurns       []ToolTurn
	Messages        []pimsg.Message
}

// Backend sends a request synchronously, calling onText (if non-nil) for each
// nonempty text chunk.
type Backend interface {
	Send(context.Context, Request, func(string)) Result
}

var (
	modelID          = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.:_/-]*$`)
	errModel         = errors.New("invalid model ID or ARN")
	errManagedPrompt = errors.New("Prompt Management ARNs are not supported; use a model ID or inference profile ID/ARN")
	errLimits        = errors.New("output limit must be nonnegative")
	errEmpty         = errors.New("enter a message or attach an image")
	errImageSize     = errors.New("image dimensions must be positive integers")
	errImage         = errors.New("images must contain inline bytes in a supported format")
	errHistory       = errors.New("each history turn must contain user and assistant text")
	errToolUse       = errors.New("the model requested a tool call; tool calls are not supported")
)

func hasText(s string) bool { return strings.TrimSpace(s) != "" }

func validTurn(turn Pair) bool { return hasText(turn.User) && hasText(turn.Assistant) }

func validateCurrent(req Request) error {
	if req.Thinking != "" && !req.Thinking.Valid() {
		return errThinkingMode
	}
	if len(req.Model) > 2048 || !modelID.MatchString(req.Model) {
		return errModel
	}
	if strings.Contains(req.Model, ":prompt/") || strings.Contains(req.Model, ":prompt-version/") {
		return errManagedPrompt
	}
	if req.MaxOutput < 0 {
		return errLimits
	}
	if !hasText(req.Text) && len(req.Images) == 0 && len(req.Context) == 0 {
		return errEmpty
	}
	for _, img := range req.Images {
		if img.Width < 1 || img.Height < 1 {
			return errImageSize
		}
		if len(img.Data) == 0 {
			return errImage
		}
		switch img.Format {
		case "png", "jpeg", "gif", "webp":
		default:
			return errImage
		}
	}
	return nil
}

func validateSend(req Request) error {
	if err := validateCurrent(req); err != nil {
		return err
	}
	for _, turn := range req.History {
		if !validTurn(turn) {
			return errHistory
		}
	}
	return nil
}

type reply struct {
	text      strings.Builder
	usage     *Usage
	toolCalls map[int]*ToolCall
	toolOrder []int
}

func (r *reply) appendToolCall(index int, id, name, arguments string) {
	if r.toolCalls == nil {
		r.toolCalls = make(map[int]*ToolCall)
	}
	call, ok := r.toolCalls[index]
	if !ok {
		call = &ToolCall{}
		r.toolCalls[index] = call
		r.toolOrder = append(r.toolOrder, index)
	}
	if id != "" {
		call.ID += id
	}
	call.Name += name
	call.Arguments += arguments
}

func (r *reply) append(chunk string, onText func(string)) {
	if chunk == "" {
		return
	}
	r.text.WriteString(chunk)
	if onText != nil {
		onText(chunk)
	}
}

// stripThinking removes Qwen-style hidden reasoning that older Ollama
// runners put in message.content even after think:false. It runs after the
// complete response is collected so a split streaming tag can never leak to
// the terminal or conversation history.
func (r *reply) stripThinking(onText func(string)) {
	raw := r.text.String()
	cleaned := stripThinkingText(raw)
	if cleaned == raw {
		return
	}
	r.text.Reset()
	r.text.WriteString(cleaned)
	if onText != nil && cleaned != "" {
		onText(cleaned)
	}
}

func stripThinkingText(raw string) string {
	text := raw
	for {
		start := strings.Index(text, "<think>")
		if start >= 0 {
			end := strings.Index(text[start+len("<think>"):], "</think>")
			if end < 0 {
				text = text[:start]
				break
			}
			end += start + len("<think>")
			text = text[:start] + text[end+len("</think>"):]
			continue
		}
		if end := strings.Index(text, "</think>"); end >= 0 {
			text = text[end+len("</think>"):]
			continue
		}
		return strings.TrimSpace(text)
	}
	return strings.TrimSpace(text)
}

// thinkStripper filters <think>...</think> blocks on the fly during streaming
// so normal text reaches the terminal on the very first token while split
// reasoning tags are never leaked.
type thinkStripper struct {
	onText      func(string)
	buf         string
	inThink     bool
	emittedText bool
}

func newThinkStripper(onText func(string)) *thinkStripper {
	return &thinkStripper{onText: onText}
}

func (s *thinkStripper) emit(text string) {
	if text == "" || s.onText == nil {
		return
	}
	if !s.emittedText {
		text = strings.TrimLeft(text, " \t\r\n")
		if text == "" {
			return
		}
		s.emittedText = true
	}
	s.onText(text)
}

func (s *thinkStripper) Write(chunk string) {
	if chunk == "" || s.onText == nil {
		return
	}
	s.buf += chunk
	for len(s.buf) > 0 {
		if s.inThink {
			if idx := strings.Index(s.buf, "</think>"); idx >= 0 {
				s.buf = s.buf[idx+len("</think>"):]
				s.inThink = false
				continue
			}
			// Keep only the longest suffix that could be a prefix of "</think>".
			keep := partialTagSuffix(s.buf, "</think>")
			s.buf = s.buf[len(s.buf)-keep:]
			return
		}
		if !s.emittedText {
			s.buf = strings.TrimLeft(s.buf, " \t\r\n")
			if s.buf == "" {
				return
			}
		}
		if idx := strings.Index(s.buf, "<think>"); idx >= 0 {
			s.emit(s.buf[:idx])
			s.buf = s.buf[idx+len("<think>"):]
			s.inThink = true
			continue
		}
		keep := partialTagSuffix(s.buf, "<think>")
		safe := len(s.buf) - keep
		if safe > 0 {
			s.emit(s.buf[:safe])
			s.buf = s.buf[safe:]
		}
		return
	}
}

func (s *thinkStripper) Flush() {
	if s.inThink || s.buf == "" {
		s.buf = ""
		return
	}
	s.emit(s.buf)
	s.buf = ""
}

func partialTagSuffix(s, tag string) int {
	maxLen := min(len(s), len(tag)-1)
	for n := maxLen; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

func (r *reply) result(ctx context.Context, stop string, err error) Result {
	// Don't wrap arbitrary context causes: they may contain private data.
	if ctx.Err() != nil {
		stop, err = "interrupted", ctx.Err()
	}
	result := Result{Text: r.text.String(), Usage: r.usage, StopReason: stop, Err: err}
	for _, index := range r.toolOrder {
		if call := r.toolCalls[index]; call != nil {
			result.ToolCalls = append(result.ToolCalls, *call)
		}
	}
	return result
}

func readUsage[T ~int | ~int32](input, output, total *T) *Usage {
	if input == nil || output == nil || total == nil || *input < 0 || *output < 0 || *total < 0 {
		return nil
	}
	return &Usage{InputTokens: int(*input), OutputTokens: int(*output), TotalTokens: int(*total)}
}
