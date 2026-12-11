package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

func runToolLoop(ctx context.Context, req Request, onText func(string), sendOnce func(context.Context, Request, func(string)) Result) Result {
	var total Usage
	gotUsage := false
	var toolTurns []ToolTurn
	withToolTurns := func(result Result) Result {
		result.ToolTurns = toolTurns
		return result
	}
	accumulate := func(u *Usage) {
		if u == nil {
			return
		}
		total.InputTokens += u.InputTokens
		total.OutputTokens += u.OutputTokens
		total.TotalTokens += u.TotalTokens
		total.CacheReadTokens += u.CacheReadTokens
		total.CacheWriteTokens += u.CacheWriteTokens
		total.CacheWrite1hTokens += u.CacheWrite1hTokens
		total.PromptIncludesCache = total.PromptIncludesCache || u.PromptIncludesCache
		gotUsage = true
	}

	for round := 0; ; round++ {
		if err := ctx.Err(); err != nil {
			return withToolTurns(Result{StopReason: "interrupted", Err: err, Usage: usageIfAny(gotUsage, total)})
		}
		result := sendOnce(ctx, req, onText)
		accumulate(result.Usage)
		if result.Err != nil || result.StopReason != "tool_use" || len(result.ToolCalls) == 0 {
			if gotUsage {
				result.Usage = &total
			}
			return withToolTurns(result)
		}

		turn := ToolTurn{
			Text:         result.Text,
			Calls:        make([]ToolCall, len(result.ToolCalls)),
			Results:      make(map[string]string, len(result.ToolCalls)),
			ResultImages: make(map[string][]Image),
		}
		execTool := func(c ToolCall) (ToolOutput, error) {
			if req.ToolRichHandler != nil {
				return req.ToolRichHandler(ctx, c)
			}
			text, err := req.ToolHandler(ctx, c)
			return ToolOutput{Text: text}, err
		}
		var runnable []ToolCall
		for i, call := range result.ToolCalls {
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%d_%d", round+1, i+1)
			}
			turn.Calls[i] = call
		}
		for _, call := range turn.Calls {
			if ctx.Err() != nil {
				turn.Results[call.ID] = "Tool not run: request interrupted"
				continue
			}
			if req.OnToolCall != nil {
				req.OnToolCall(call)
			}
			if !hasTool(req.Tools, call.Name) {
				turn.Results[call.ID] = "Tool error: unsupported tool " + call.Name
				continue
			}
			runnable = append(runnable, call)
		}
		finish := func(call ToolCall, started time.Time, out ToolOutput, err error) {
			if req.OnToolResult != nil {
				req.OnToolResult(call, time.Since(started), out, err)
			}
			if err != nil {
				text := "Tool error: " + safeToolError(err)
				if out.Text != "" {
					text += "\n" + out.Text
				}
				out = ToolOutput{Text: text}
			}
			turn.Results[call.ID] = out.Text
			if len(out.Images) > 0 {
				turn.ResultImages[call.ID] = out.Images
			}
		}
		if req.SerialTools {
			for _, call := range runnable {
				started := time.Now()
				out, err := execTool(call)
				finish(call, started, out, err)
			}
		} else if len(runnable) == 1 {
			call := runnable[0]
			started := time.Now()
			out, err := execTool(call)
			finish(call, started, out, err)
		} else if len(runnable) > 1 {
			type toolRunResult struct {
				out     ToolOutput
				err     error
				started time.Time
			}
			results := make([]toolRunResult, len(runnable))
			var wg sync.WaitGroup
			for j, item := range runnable {
				wg.Go(func() {
					started := time.Now()
					out, err := execTool(item)
					results[j] = toolRunResult{out: out, err: err, started: started}
				})
			}
			wg.Wait()
			for j, item := range runnable {
				r := results[j]
				finish(item, r.started, r.out, r.err)
			}
		}
		toolTurns = append(toolTurns, turn)
		req.ToolTurns = append(req.ToolTurns, turn)
		if err := ctx.Err(); err != nil {
			return withToolTurns(Result{StopReason: "interrupted", Err: err, Usage: usageIfAny(gotUsage, total)})
		}
		// Explicit tool requests require a tool on the first turn only. After
		// tool results are returned, let the model answer normally.
		req.ToolChoice = "auto"

	}
}

func usageIfAny(ok bool, usage Usage) *Usage {
	if ok {
		return &usage
	}
	return nil
}

func hasTool(tools []ToolDefinition, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func safeToolError(err error) string {
	text := strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, err.Error())
	if len(text) > 500 {
		text = text[:500]
	}
	return text
}

func parseToolInputMap(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}
