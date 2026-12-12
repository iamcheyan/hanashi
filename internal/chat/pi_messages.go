package chat

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

// piToolChanges describes the executable tool list as a Pi system patch.
func piToolChanges(context []pimsg.Message, tools []ToolDefinition) (*pimsg.Message, error) {
	patch := pimsg.Message{Role: pimsg.RoleSystem, Timestamp: time.Now().UnixMilli()}
	patch.SetContentText("")
	var previous []pimsg.Tool
	if system := pimsg.CurrentSystemMessage(context); system != nil {
		previous = system.ToolsAdded
	}
	byName := make(map[string]pimsg.Tool, len(previous))
	for _, tool := range previous {
		byName[tool.Name] = tool
	}
	for _, tool := range tools {
		parameters, err := json.Marshal(tool.Parameters)
		if err != nil {
			return nil, err
		}
		old, exists := byName[tool.Name]
		delete(byName, tool.Name)
		if !exists || old.Description != tool.Description || !bytes.Equal(old.Parameters, parameters) || len(old.ConstrainedSampling) != 0 {
			patch.ToolsAdded = append(patch.ToolsAdded, pimsg.Tool{Name: tool.Name, Description: tool.Description, Parameters: parameters})
		}
	}
	for _, tool := range previous {
		if _, removed := byName[tool.Name]; removed {
			patch.ToolsRemoved = append(patch.ToolsRemoved, pimsg.ToolReference{Name: tool.Name})
		}
	}
	if len(patch.ToolsAdded)+len(patch.ToolsRemoved) == 0 {
		return nil, nil
	}
	return &patch, nil
}

func piImageBlocks(images []Image) []pimsg.Content {
	blocks := make([]pimsg.Content, 0, len(images))
	for _, image := range images {
		blocks = append(blocks, pimsg.Content{Type: pimsg.BlockImage, Data: base64.StdEncoding.EncodeToString(image.Data), MimeType: "image/" + image.Format})
	}
	return blocks
}

func PiUserMessage(prompt Prompt) pimsg.Message {
	return pimsg.UserMessage(prompt.Text, piImageBlocks(prompt.Images), time.Now().UnixMilli())
}

func piAssistantMessage(req Request, result Result) pimsg.Message {
	reason := "stop"
	switch {
	case result.StopReason == "interrupted":
		reason = "aborted"
	case result.Err != nil || result.StopReason == "error":
		reason = "error"
	case result.StopReason == "tool_use":
		reason = "toolUse"
	case result.StopReason == "max_tokens":
		reason = "length"
	}
	message := pimsg.Message{Role: pimsg.RoleAssistant, API: req.API, Provider: req.Provider, Model: req.Model, Timestamp: time.Now().UnixMilli(), StopReason: reason, Usage: &pimsg.Usage{}}
	if result.Err != nil {
		message.ErrorMessage = result.Err.Error()
	}
	if usage := result.Usage; usage != nil {
		message.Usage = &pimsg.Usage{Input: usage.UncachedInput(), Output: usage.OutputTokens, CacheRead: usage.CacheReadTokens, CacheWrite: usage.CacheWriteTokens, CacheWrite1h: usage.CacheWrite1hTokens, TotalTokens: usage.TotalTokens}
	}
	if len(result.AssistantBlocks) > 0 {
		blocks := append([]pimsg.Content(nil), result.AssistantBlocks...)
		callIndex := 0
		for i := range blocks {
			if blocks[i].Type == pimsg.BlockToolCall && callIndex < len(result.ToolCalls) {
				call := result.ToolCalls[callIndex]
				blocks[i].ID = call.ID
				blocks[i].Arguments, _ = json.Marshal(parseToolInputMap(call.Arguments))
				callIndex++
			}
		}
		message.SetContentBlocks(blocks)
		return message
	}
	blocks := make([]pimsg.Content, 0, len(result.ToolCalls)+1)
	if result.Text != "" {
		blocks = append(blocks, pimsg.Content{Type: pimsg.BlockText, Text: result.Text})
	}
	for _, call := range result.ToolCalls {
		arguments, _ := json.Marshal(parseToolInputMap(call.Arguments))
		blocks = append(blocks, pimsg.Content{Type: pimsg.BlockToolCall, ID: call.ID, Name: call.Name, Arguments: arguments})
	}
	message.SetContentBlocks(blocks)
	return message
}

func piToolResult(call ToolCall, text string, images []Image, isError bool) pimsg.Message {
	message := pimsg.Message{Role: pimsg.RoleToolResult, ToolCallID: call.ID, ToolName: call.Name, Timestamp: time.Now().UnixMilli(), IsError: isError}
	message.SetContentBlocks(append([]pimsg.Content{{Type: pimsg.BlockText, Text: text}}, piImageBlocks(images)...))
	return message
}
