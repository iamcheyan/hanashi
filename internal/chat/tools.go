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
			return Result{StopReason: "interrupted", Err: err, Usage: usageIfAny(gotUsage, total)}
		}
		result := sendOnce(ctx, req, onText)
		accumulate(result.Usage)
		if result.Err != nil || result.StopReason != "tool_use" || len(result.ToolCalls) == 0 {
			if gotUsage {
				result.Usage = &total
			}
			return result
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
		type scheduledCall struct {
			index int
			call  ToolCall
		}
		var runnable []scheduledCall
		for i, call := range result.ToolCalls {
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%d_%d", round+1, i+1)
			}
			turn.Calls[i] = call
			if err := ctx.Err(); err != nil {
				return Result{StopReason: "interrupted", Err: err, Usage: usageIfAny(gotUsage, total)}
			}
			if req.OnToolCall != nil {
				req.OnToolCall(call)
			}
			if !hasTool(req.Tools, call.Name) {
				turn.Results[call.ID] = "Tool error: unsupported tool " + call.Name
				continue
			}
			runnable = append(runnable, scheduledCall{index: i, call: call})
		}
		if len(runnable) == 1 {
			c := runnable[0].call
			t0 := time.Now()
			out, err := execTool(c)
			elapsed := time.Since(t0)
			if req.OnToolResult != nil {
				req.OnToolResult(c, elapsed, out, err)
			}
			if err != nil {
				out = ToolOutput{Text: "Tool error: " + safeToolError(err)}
			}
			turn.Results[c.ID] = out.Text
			if len(out.Images) > 0 {
				turn.ResultImages[c.ID] = out.Images
			}
		} else if len(runnable) > 1 {
			type toolRunResult struct {
				out     ToolOutput
				err     error
				elapsed time.Duration
			}
			results := make([]toolRunResult, len(runnable))
			var wg sync.WaitGroup
			for j, item := range runnable {
				wg.Add(1)
				go func(pos int, c ToolCall) {
					defer wg.Done()
					t0 := time.Now()
					out, err := execTool(c)
					results[pos] = toolRunResult{out: out, err: err, elapsed: time.Since(t0)}
				}(j, item.call)
			}
			wg.Wait()
			if err := ctx.Err(); err != nil {
				return Result{StopReason: "interrupted", Err: err, Usage: usageIfAny(gotUsage, total)}
			}
			for j, item := range runnable {
				r := results[j]
				if req.OnToolResult != nil {
					req.OnToolResult(item.call, r.elapsed, r.out, r.err)
				}
				out := r.out
				if r.err != nil {
					out = ToolOutput{Text: "Tool error: " + safeToolError(r.err)}
				}
				turn.Results[item.call.ID] = out.Text
				if len(out.Images) > 0 {
					turn.ResultImages[item.call.ID] = out.Images
				}
			}
		}
		req.ToolTurns = append(req.ToolTurns, turn)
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
