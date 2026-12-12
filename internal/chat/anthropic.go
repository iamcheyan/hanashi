package chat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

func (b *OpenAI) authenticate(req *http.Request) {
	if b.apiKey == "" {
		return
	}
	if b.anthropic {
		req.Header.Set("x-api-key", b.apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+b.apiKey)
	}
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicBlock struct {
	Thinking     *string                `json:"thinking,omitempty"`
	Signature    string                 `json:"signature,omitempty"`
	Data         string                 `json:"data,omitempty"`
	IsError      bool                   `json:"is_error,omitempty"`
	Type         string                 `json:"type"`
	Text         string                 `json:"text,omitempty"`
	Source       *anthropicSource       `json:"source,omitempty"`
	ID           string                 `json:"id,omitempty"`
	Name         string                 `json:"name,omitempty"`
	Input        any                    `json:"input,omitempty"`
	ToolUseID    string                 `json:"tool_use_id,omitempty"`
	Content      any                    `json:"content,omitempty"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}
type anthropicSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type anthropicResponseBlock struct {
	Type, ID, Name, Text, Thinking, Signature, Data string
	Input                                           json.RawMessage
}

type anthropicTool struct {
	Name         string                 `json:"name"`
	Description  string                 `json:"description,omitempty"`
	InputSchema  map[string]any         `json:"input_schema"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

func (b *OpenAI) sendAnthropic(ctx context.Context, req Request, onText func(string)) Result {
	var reply reply
	fail := func(err error) Result { return reply.result(ctx, "error", err) }
	if err := validateSend(req); err != nil {
		return fail(err)
	}
	var replayErr error
	req, replayErr = withPiContext(req, true)
	if replayErr != nil {
		return fail(replayErr)
	}
	payload := struct {
		Model      string          `json:"model"`
		System     string          `json:"system,omitempty"`
		MaxTokens  int             `json:"max_tokens"`
		Stream     bool            `json:"stream"`
		Messages   []oaMessage     `json:"messages"`
		Tools      []anthropicTool `json:"tools,omitempty"`
		ToolChoice map[string]any  `json:"tool_choice,omitempty"`
	}{Model: req.Model, System: req.System, MaxTokens: req.MaxOutput, Stream: b.stream}
	for _, turn := range req.History {
		payload.Messages = append(payload.Messages, oaMessage{Role: "user", Content: turn.User}, oaMessage{Role: "assistant", Content: turn.Assistant})
	}
	appendPrompt := func(prompt Prompt) {
		var blocks []anthropicBlock
		for _, image := range prompt.Images {
			blocks = append(blocks, anthropicBlock{Type: "image", Source: &anthropicSource{Type: "base64", MediaType: "image/" + image.Format, Data: base64.StdEncoding.EncodeToString(image.Data)}})
		}
		if hasText(prompt.Text) {
			blocks = append(blocks, anthropicBlock{Type: "text", Text: prompt.Text})
		}
		payload.Messages = append(payload.Messages, oaMessage{Role: "user", Content: blocks})
	}
	appendPrompt(Prompt{Text: req.Text, Images: req.Images})
	for _, prompt := range req.InitialSteering {
		appendPrompt(prompt)
	}

	for i, turn := range req.ToolTurns {
		var assistantBlocks []anthropicBlock
		if len(turn.AssistantBlocks) > 0 {
			for _, block := range turn.AssistantBlocks {
				switch block.Type {
				case pimsg.BlockText:
					if hasText(block.Text) {
						assistantBlocks = append(assistantBlocks, anthropicBlock{Type: "text", Text: block.Text})
					}
				case pimsg.BlockThinking:
					switch {
					case block.Redacted:
						assistantBlocks = append(assistantBlocks, anthropicBlock{Type: "redacted_thinking", Data: block.ThinkingSignature})
					case strings.TrimSpace(block.ThinkingSignature) != "":
						assistantBlocks = append(assistantBlocks, anthropicBlock{Type: "thinking", Thinking: &block.Thinking, Signature: block.ThinkingSignature})
					case hasText(block.Thinking):
						assistantBlocks = append(assistantBlocks, anthropicBlock{Type: "text", Text: block.Thinking})
					}
				case pimsg.BlockToolCall:
					assistantBlocks = append(assistantBlocks, anthropicBlock{Type: "tool_use", ID: block.ID, Name: block.Name, Input: parseToolInputMap(string(block.Arguments))})
				}
			}
		} else {
			if hasText(turn.Text) {
				assistantBlocks = append(assistantBlocks, anthropicBlock{Type: "text", Text: turn.Text})
			}
			for _, call := range turn.Calls {
				assistantBlocks = append(assistantBlocks, anthropicBlock{Type: "tool_use", ID: call.ID, Name: call.Name, Input: parseToolInputMap(call.Arguments)})
			}
		}
		payload.Messages = append(payload.Messages, oaMessage{Role: "assistant", Content: assistantBlocks})
		var resultBlocks []anthropicBlock
		for _, call := range turn.Calls {
			var content any = turn.Results[call.ID]
			if imgs := turn.ResultImages[call.ID]; len(imgs) > 0 {
				parts := make([]anthropicBlock, 0, len(imgs)+1)
				if turn.Results[call.ID] != "" {
					parts = append(parts, anthropicBlock{Type: "text", Text: turn.Results[call.ID]})
				}
				for _, img := range imgs {
					parts = append(parts, anthropicBlock{
						Type: "image",
						Source: &anthropicSource{
							Type:      "base64",
							MediaType: "image/" + img.Format,
							Data:      base64.StdEncoding.EncodeToString(img.Data),
						},
					})
				}
				content = parts
			}
			resultBlocks = append(resultBlocks, anthropicBlock{
				Type:      "tool_result",
				ToolUseID: call.ID,
				IsError:   turn.ResultErrors[call.ID],
				Content:   content,
			})
		}
		if i == len(req.ToolTurns)-1 && len(resultBlocks) > 0 {
			resultBlocks[len(resultBlocks)-1].CacheControl = &anthropicCacheControl{Type: "ephemeral"}
		}
		if len(resultBlocks) > 0 {
			payload.Messages = append(payload.Messages, oaMessage{Role: "user", Content: resultBlocks})
		}
		for _, prompt := range turn.Following {
			appendPrompt(prompt)
		}
	}
	for _, tool := range req.Tools {
		payload.Tools = append(payload.Tools, anthropicTool{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: tool.Parameters,
		})
	}
	if len(payload.Tools) > 0 {
		payload.Tools[len(payload.Tools)-1].CacheControl = &anthropicCacheControl{Type: "ephemeral"}
		switch req.ToolChoice {
		case "", "auto":
		case "required":
			payload.ToolChoice = map[string]any{"type": "any"}
		case "none":
			payload.ToolChoice = map[string]any{"type": "none"}
		default:
			return fail(errors.New("invalid tool choice"))
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fail(errOAReply)
	}
	u := *b.endpoint
	u.Path = strings.TrimSuffix(u.Path, "/chat/completions") + "/messages"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return fail(errEndpoint)
	}
	request.GetBody = nil
	request.Header.Set("Content-Type", "application/json")
	b.authenticate(request)
	response, err := b.client.Do(request)
	if err != nil {
		return fail(openAIIoError(err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fail(providerHTTPError("Anthropic", response.StatusCode, readOpenAIRejection(response.Body)))
	}
	var reason string
	blocks := make(map[int]pimsg.Content)
	record := func(index int, block anthropicResponseBlock, arguments string) {
		switch block.Type {
		case "text":
			blocks[index] = pimsg.Content{Type: pimsg.BlockText, Text: block.Text}
			reply.append(block.Text, onText)
		case "tool_use":
			blocks[index] = pimsg.Content{Type: pimsg.BlockToolCall, Name: block.Name}
			reply.appendToolCall(index, block.ID, block.Name, arguments)
		case "thinking":
			blocks[index] = pimsg.Content{Type: pimsg.BlockThinking, Thinking: block.Thinking, ThinkingSignature: block.Signature}
		case "redacted_thinking":
			blocks[index] = pimsg.Content{Type: pimsg.BlockThinking, Redacted: true, ThinkingSignature: block.Data}
		}
	}
	finalize := func(stop string, err error) Result {
		result := reply.result(ctx, stop, err)
		for _, index := range slices.Sorted(maps.Keys(blocks)) {
			result.AssistantBlocks = append(result.AssistantBlocks, blocks[index])
		}
		return result
	}
	done := errors.New("Anthropic message complete")
	consume := func(raw []byte) error {
		var event struct {
			Type         string                  `json:"type"`
			Index        int                     `json:"index"`
			ContentBlock *anthropicResponseBlock `json:"content_block"`
			Content      []anthropicResponseBlock
			StopReason   string `json:"stop_reason"`
			Delta        struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
				Thinking    string
				Signature   string
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage struct {
				Input      int `json:"input_tokens"`
				Output     int `json:"output_tokens"`
				CacheRead  int `json:"cache_read_input_tokens"`
				CacheWrite int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
			Message struct {
				Usage struct {
					Input      int `json:"input_tokens"`
					Output     int `json:"output_tokens"`
					CacheRead  int `json:"cache_read_input_tokens"`
					CacheWrite int `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &event) != nil || event.Type == "error" {
			return errOAReply
		}
		if reply.usage == nil {
			reply.usage = &Usage{}
		}
		switch event.Type {
		case "message":
			reason = event.StopReason
			reply.usage.InputTokens, reply.usage.OutputTokens = event.Usage.Input, event.Usage.Output
			reply.usage.CacheReadTokens = max(0, event.Usage.CacheRead)
			reply.usage.CacheWriteTokens = max(0, event.Usage.CacheWrite)
			for i, block := range event.Content {
				record(i, block, string(block.Input))
			}
		case "message_start":
			reply.usage.InputTokens, reply.usage.OutputTokens = event.Message.Usage.Input, event.Message.Usage.Output
			reply.usage.CacheReadTokens = max(0, event.Message.Usage.CacheRead)
			reply.usage.CacheWriteTokens = max(0, event.Message.Usage.CacheWrite)
		case "content_block_start":
			if event.ContentBlock != nil {
				record(event.Index, *event.ContentBlock, "")
			}
		case "content_block_delta":
			block := blocks[event.Index]
			switch event.Delta.Type {
			case "text_delta":
				block.Type = pimsg.BlockText
				block.Text += event.Delta.Text
				blocks[event.Index] = block
				reply.append(event.Delta.Text, onText)
			case "input_json_delta":
				reply.appendToolCall(event.Index, "", "", event.Delta.PartialJSON)
			case "thinking_delta":
				block.Type = pimsg.BlockThinking
				block.Thinking += event.Delta.Thinking
				blocks[event.Index] = block
			case "signature_delta":
				block.ThinkingSignature += event.Delta.Signature
				blocks[event.Index] = block
			}
		case "message_delta":
			reason = event.Delta.StopReason
			reply.usage.OutputTokens = event.Usage.Output
		case "message_stop":
			return done
		}
		reply.usage.TotalTokens = reply.usage.InputTokens + reply.usage.OutputTokens + reply.usage.CacheReadTokens + reply.usage.CacheWriteTokens
		return nil
	}
	reader := &io.LimitedReader{R: response.Body, N: maxResponse + 1}
	if b.stream {
		err = readOpenAISSE(ctx, reader, consume)
		if errors.Is(err, done) {
			err = nil
		}
	} else {
		var raw []byte
		raw, err = io.ReadAll(reader)
		if err == nil && reader.N > 0 {
			err = consume(raw)
		}
		if reader.N == 0 {
			err = errOALimit
		}
	}
	if err != nil {
		return finalize("error", err)
	}
	switch reason {
	case "end_turn", "stop_sequence":
		if len(reply.toolOrder) > 0 && len(req.Tools) > 0 && req.hasToolHandler() {
			return finalize("tool_use", nil)
		}
		return finalize("end_turn", nil)
	case "max_tokens":
		return finalize("max_tokens", nil)
	case "tool_use":
		if len(reply.toolOrder) > 0 && len(req.Tools) > 0 && req.hasToolHandler() {
			return finalize("tool_use", nil)
		}
		return finalize("tool_use", errToolUse)
	default:
		return finalize("error", errOAIncomplete)
	}
}

// listAnthropicModels follows native pagination with a bounded response budget.
func (b *OpenAI) listAnthropicModels(ctx context.Context) ([]string, error) {
	var models []string
	cursor := ""
	seen := make(map[string]bool)
	remaining := int64(maxResponse)
	for {
		u := *b.endpoint
		u.Path = strings.TrimSuffix(u.Path, "/chat/completions") + "/models"
		query := u.Query()
		query.Set("limit", "1000")
		if cursor != "" {
			query.Set("after_id", cursor)
		}
		u.RawQuery = query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, errEndpoint
		}
		b.authenticate(request)
		response, err := b.client.Do(request)
		if err != nil {
			return nil, openAIIoError(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(response.Body, remaining+1))
		response.Body.Close()
		remaining -= int64(len(data))
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("Anthropic model lookup failed (HTTP %d)", response.StatusCode)
		}
		if readErr != nil || remaining < 0 {
			return nil, errOAReply
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if json.Unmarshal(data, &page) != nil || page.Data == nil {
			return nil, errOAReply
		}
		for _, model := range page.Data {
			if len(model.ID) > 2048 || !modelID.MatchString(model.ID) {
				return nil, errOAReply
			}
			models = append(models, model.ID)
		}
		if !page.HasMore {
			return models, nil
		}
		if page.LastID == "" || seen[page.LastID] {
			return nil, errOAReply
		}
		cursor = page.LastID
		seen[cursor] = true
	}
}

// Messages requires max_tokens. Read the model's advertised maximum instead of
// imposing a client-selected default on every model.
func (b *OpenAI) anthropicOutputLimit(ctx context.Context, model string) (int, error) {
	if strings.Contains(model, "/") {
		return 0, errors.New("model output capacity lookup requires an Anthropic model ID")
	}
	response, err := b.modelRequest(ctx, http.MethodGet, "/v1/models/"+model, nil)
	if err != nil {
		return 0, fmt.Errorf("read model output capacity: %w", err)
	}
	defer response.Body.Close()
	var metadata anthropicModelInfo
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&metadata); err != nil {
		return 0, errOAReply
	}
	if metadata.MaxTokens < 1 {
		return 0, errors.New("model metadata has no output capacity")
	}
	return metadata.MaxTokens, nil
}

type anthropicModelInfo struct {
	MaxTokens int `json:"max_tokens"`
}
