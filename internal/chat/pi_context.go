package chat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

// withPiContext adapts the active session path to the wire builders' ordered
// prompt and tool batches. The caller's current request stays unmodified.
func withPiContext(req Request, anthropic ...bool) (Request, error) {
	replayThinking := len(anthropic) != 0 && anthropic[0]
	if len(req.Context) == 0 {
		return req, nil
	}
	var initial []Prompt
	var turns []ToolTurn
	var first *Prompt
	addPrompt := func(prompt Prompt) {
		if first == nil {
			first = &prompt
			return
		}
		if len(turns) == 0 {
			initial = append(initial, prompt)
			return
		}
		turn := &turns[len(turns)-1]
		turn.Following = append(turn.Following, prompt)
	}
	for _, message := range req.Context {
		if message.Role == pimsg.RoleAssistant && (message.StopReason == pimsg.StopError || message.StopReason == pimsg.StopAborted) {
			continue
		}
		switch message.Role {
		case pimsg.RoleSystem:
			continue
		case pimsg.RoleBranchSummary:
			addPrompt(Prompt{Text: "The following is a summary of a branch that this conversation came back from:\n\n<summary>\n" + message.Summary + "</summary>"})
		case pimsg.RoleCompactionSummary:
			addPrompt(Prompt{Text: "The conversation history before this point was compacted into the following summary:\n\n<summary>\n" + message.Summary + "\n</summary>"})
		case pimsg.RoleUser, pimsg.RoleCustom:
			prompt, err := piPrompt(message)
			if err != nil {
				return req, err
			}
			addPrompt(prompt)
		case pimsg.RoleAssistant:
			if first == nil {
				return req, fmt.Errorf("Pi assistant message has no preceding prompt")
			}
			batch := ToolTurn{Results: make(map[string]string), ResultImages: make(map[string][]Image), ResultErrors: make(map[string]bool)}
			for _, block := range message.ContentBlocks() {
				switch block.Type {
				case pimsg.BlockText:
					batch.Text += block.Text
				case pimsg.BlockToolCall:
					batch.Calls = append(batch.Calls, ToolCall{ID: block.ID, Name: block.Name, Arguments: string(block.Arguments)})
				case pimsg.BlockThinking:
					if message.Provider != req.Provider || message.API != req.API || message.Model != req.Model {
						continue
					}
					if block.ThinkingSignature == "" && !block.Redacted && strings.TrimSpace(block.Thinking) == "" {
						continue
					}
					if !replayThinking {
						return req, fmt.Errorf("provider cannot replay Pi thinking blocks yet")
					}
				default:
					return req, fmt.Errorf("provider cannot replay Pi assistant block %q", block.Type)
				}
				if replayThinking {
					batch.AssistantBlocks = append(batch.AssistantBlocks, block)
				}
			}
			if batch.Text != "" || len(batch.Calls) > 0 || len(batch.AssistantBlocks) > 0 {
				turns = append(turns, batch)
			}
		case pimsg.RoleToolResult:
			if len(turns) == 0 {
				return req, fmt.Errorf("Pi tool result %q has no preceding call", message.ToolCallID)
			}
			batch := &turns[len(turns)-1]
			matched := false
			for _, call := range batch.Calls {
				if call.ID == message.ToolCallID {
					matched = true
					break
				}
			}
			if !matched {
				return req, fmt.Errorf("Pi tool result %q has no matching call", message.ToolCallID)
			}
			output, err := piPrompt(message)
			if err != nil {
				return req, err
			}
			batch.Results[message.ToolCallID], batch.ResultImages[message.ToolCallID] = output.Text, output.Images
			batch.ResultErrors[message.ToolCallID] = message.IsError
		case pimsg.RoleBashExecution:
			if message.ExcludeFromContext == nil || !*message.ExcludeFromContext {
				addPrompt(Prompt{Text: piBashExecutionText(message)})
			}
		default:
			return req, fmt.Errorf("provider cannot replay Pi message role %q", message.Role)
		}
	}
	// Pi synthesizes missing tool results when a branch ends after a tool call.
	for _, turn := range turns {
		for _, call := range turn.Calls {
			if _, ok := turn.Results[call.ID]; !ok {
				turn.Results[call.ID] = "No result provided"
				turn.ResultErrors[call.ID] = true
			}
		}
	}
	if system := pimsg.CurrentSystemMessage(req.Context); system != nil {
		req.System = strings.TrimSpace(req.System + "\n\n" + system.SystemPrompt())
	}

	if first == nil {
		return req, nil
	}
	if req.Text != "" || len(req.Images) != 0 {
		addPrompt(Prompt{Text: req.Text, Images: req.Images})
	}
	for _, prompt := range req.InitialSteering {
		addPrompt(prompt)
	}
	req.Text, req.Images, req.InitialSteering = first.Text, first.Images, initial
	req.ToolTurns = append(turns, req.ToolTurns...)
	return req, nil
}

func piPrompt(message pimsg.Message) (Prompt, error) {
	var prompt Prompt
	for _, content := range message.ContentBlocks() {
		switch content.Type {
		case pimsg.BlockText:
			prompt.Text += content.Text
		case pimsg.BlockImage:
			format, ok := strings.CutPrefix(content.MimeType, "image/")
			if !ok {
				return Prompt{}, fmt.Errorf("unsupported Pi image type %q", content.MimeType)
			}
			data, err := base64.StdEncoding.DecodeString(content.Data)
			if err != nil || len(data) == 0 {
				return Prompt{}, fmt.Errorf("invalid Pi image data")
			}
			prompt.Images = append(prompt.Images, Image{Data: data, Format: format})
		default:
			return Prompt{}, fmt.Errorf("provider cannot replay Pi %s block %q", message.Role, content.Type)
		}
	}
	if len(message.Content) != 0 && !json.Valid(message.Content) {
		return Prompt{}, fmt.Errorf("invalid Pi message content")
	}
	return prompt, nil
}

// piBashExecutionText renders recorded output using Pi's convertToLlm format.
func piBashExecutionText(message pimsg.Message) string {
	const fence = "```"
	text := "Ran `" + message.Command + "`\n"
	if message.Output == "" {
		text += "(no output)"
	} else {
		text += fence + "\n" + message.Output + "\n" + fence
	}
	if message.Cancelled {
		text += "\n\n(command cancelled)"
	} else if message.ExitCode != nil && *message.ExitCode != 0 {
		text += fmt.Sprintf("\n\nCommand exited with code %d", *message.ExitCode)
	}
	if message.Truncated {
		note := "Output truncated"
		switch {
		case message.FullOutputPath != "":
			note += ". Full output: " + message.FullOutputPath
		case message.FullOutputError != "":
			note += ". Could not save the full output: " + message.FullOutputError
		}
		text += "\n\n[" + note + "]"
	}
	return text
}

// withoutRequestImages applies Pi's image block at the provider boundary. The
// session and queued prompts retain their original content.
func withoutRequestImages(req Request) Request {
	userPlaceholder, toolPlaceholder := "Image reading is disabled.", "Image reading is disabled."
	if req.ImageUnsupported {
		userPlaceholder, toolPlaceholder = "(image omitted: model does not support images)", "(tool image omitted: model does not support images)"
	}
	appendNotice := func(text, placeholder string) string {
		if text == "" {
			return placeholder
		}
		return text + "\n" + placeholder
	}
	stripPrompts := func(prompts []Prompt) []Prompt {
		prompts = slices.Clone(prompts)
		for i := range prompts {
			if len(prompts[i].Images) > 0 {
				prompts[i].Text = appendNotice(prompts[i].Text, userPlaceholder)
				prompts[i].Images = nil
			}
		}
		return prompts
	}
	if len(req.Images) > 0 {
		req.Text, req.Images = appendNotice(req.Text, userPlaceholder), nil
	}
	req.InitialSteering = stripPrompts(req.InitialSteering)
	req.ToolTurns = slices.Clone(req.ToolTurns)
	for i := range req.ToolTurns {
		turn := &req.ToolTurns[i]
		turn.Following = stripPrompts(turn.Following)
		if len(turn.ResultImages) > 0 {
			turn.Results = maps.Clone(turn.Results)
			if turn.Results == nil {
				turn.Results = make(map[string]string)
			}
			for id, images := range turn.ResultImages {
				if len(images) > 0 {
					turn.Results[id] = appendNotice(turn.Results[id], toolPlaceholder)
				}
			}
			turn.ResultImages = nil
		}
	}
	req.Context = slices.Clone(req.Context)
	for i := range req.Context {
		msg := &req.Context[i]
		if msg.Role != pimsg.RoleUser && msg.Role != pimsg.RoleToolResult && msg.Role != pimsg.RoleCustom {
			continue
		}
		blocks := msg.ContentBlocks()
		if !slices.ContainsFunc(blocks, func(b pimsg.Content) bool { return b.Type == pimsg.BlockImage }) {
			continue
		}
		filtered := blocks[:0]
		for _, block := range blocks {
			if block.Type == pimsg.BlockImage {
				placeholder := userPlaceholder
				if msg.Role == pimsg.RoleToolResult {
					placeholder = toolPlaceholder
				}
				if len(filtered) > 0 && filtered[len(filtered)-1].Type == pimsg.BlockText && filtered[len(filtered)-1].Text == placeholder {
					continue
				}
				block = pimsg.Content{Type: pimsg.BlockText, Text: placeholder}
			}
			filtered = append(filtered, block)
		}
		msg.SetContentBlocks(filtered)
	}
	return req
}
