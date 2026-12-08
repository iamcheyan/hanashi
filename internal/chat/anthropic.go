package chat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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

type anthropicBlock struct {
	Type   string           `json:"type"`
	Text   string           `json:"text,omitempty"`
	Source *anthropicSource `json:"source,omitempty"`
}
type anthropicSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

func (b *OpenAI) sendAnthropic(ctx context.Context, req Request, onText func(string)) Result {
	var reply reply
	fail := func(err error) Result { return reply.result(ctx, "error", err) }
	if err := validateSend(req); err != nil {
		return fail(err)
	}
	if req.Thinking == ThinkingOn {
		return fail(errors.New("explicit Anthropic thinking is not supported; use /think auto or /think off"))
	}
	payload := struct {
		Model     string      `json:"model"`
		System    string      `json:"system,omitempty"`
		MaxTokens int         `json:"max_tokens"`
		Stream    bool        `json:"stream"`
		Messages  []oaMessage `json:"messages"`
	}{Model: req.Model, System: req.System, MaxTokens: req.MaxOutput, Stream: b.stream}
	if payload.MaxTokens == 256000 {
		payload.MaxTokens = 4096
	}
	for _, turn := range req.History {
		payload.Messages = append(payload.Messages, oaMessage{Role: "user", Content: turn.User}, oaMessage{Role: "assistant", Content: turn.Assistant})
	}
	var blocks []anthropicBlock
	for _, image := range req.Images {
		blocks = append(blocks, anthropicBlock{Type: "image", Source: &anthropicSource{Type: "base64", MediaType: "image/" + image.Format, Data: base64.StdEncoding.EncodeToString(image.Data)}})
	}
	if hasText(req.Text) {
		blocks = append(blocks, anthropicBlock{Type: "text", Text: req.Text})
	}
	payload.Messages = append(payload.Messages, oaMessage{Role: "user", Content: blocks})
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
		return fail(fmt.Errorf("Anthropic request failed (HTTP %d)", response.StatusCode))
	}
	var reason string
	done := errors.New("Anthropic message complete")
	consume := func(raw []byte) error {
		var event struct {
			Type       string           `json:"type"`
			Content    []anthropicBlock `json:"content"`
			StopReason string           `json:"stop_reason"`
			Delta      struct {
				Type       string `json:"type"`
				Text       string `json:"text"`
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Usage struct {
				Input  int `json:"input_tokens"`
				Output int `json:"output_tokens"`
			} `json:"usage"`
			Message struct {
				Usage struct {
					Input  int `json:"input_tokens"`
					Output int `json:"output_tokens"`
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
			for _, block := range event.Content {
				if block.Type == "text" {
					reply.append(block.Text, onText)
				}
			}
		case "message_start":
			reply.usage.InputTokens, reply.usage.OutputTokens = event.Message.Usage.Input, event.Message.Usage.Output
		case "content_block_delta":
			if event.Delta.Type == "text_delta" {
				reply.append(event.Delta.Text, onText)
			}
		case "message_delta":
			reason = event.Delta.StopReason
			reply.usage.OutputTokens = event.Usage.Output
		case "message_stop":
			return done
		}
		reply.usage.TotalTokens = reply.usage.InputTokens + reply.usage.OutputTokens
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
		return fail(err)
	}
	switch reason {
	case "end_turn", "stop_sequence":
		return reply.result(ctx, "end_turn", nil)
	case "max_tokens":
		return reply.result(ctx, "max_tokens", nil)
	case "tool_use":
		return reply.result(ctx, "tool_use", errToolUse)
	default:
		return fail(errOAIncomplete)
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
