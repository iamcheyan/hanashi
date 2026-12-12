package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

func runToolLoop(ctx context.Context, req Request, onText func(string), sendOnce func(context.Context, Request, func(string)) Result) Result {
	var total Usage
	gotUsage := false
	var toolTurns []ToolTurn
	var messages []pimsg.Message
	emit := func(message pimsg.Message) error {
		if req.OnMessage == nil {
			return nil
		}
		if err := req.OnMessage(message); err != nil {
			return err
		}
		messages = append(messages, message)
		return nil
	}
	emitPrompts := func(prompts []Prompt) error {
		for _, prompt := range prompts {
			if err := emit(PiUserMessage(prompt)); err != nil {
				return err
			}
		}
		return nil
	}
	withToolTurns := func(result Result) Result {
		result.ToolTurns = toolTurns
		result.Messages = messages
		return result
	}
	failed := func(err error) Result {
		return withToolTurns(Result{Err: err, StopReason: "error", Usage: usageIfAny(gotUsage, total)})
	}
	if ctx.Err() == nil {
		if req.ProjectContext != nil {
			patch, err := piToolChanges(req.ProjectContext(), req.Tools)
			if err != nil {
				return failed(err)
			}
			if patch != nil {
				if err := emit(*patch); err != nil {
					return failed(err)
				}
			}
		}
		if err := emitPrompts([]Prompt{{Text: req.Text, Images: req.Images}}); err != nil {
			return failed(err)
		}
	}
	if req.Steering != nil && ctx.Err() == nil {
		req.InitialSteering = req.Steering()
		if err := emitPrompts(req.InitialSteering); err != nil {
			return failed(err)
		}
		if len(req.InitialSteering) > 0 && req.OnPrompts != nil {
			req.OnPrompts(Result{}, req.InitialSteering)
		}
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

	resumeSteering := func() error {
		if req.ProjectContext == nil || req.Steering == nil || ctx.Err() != nil {
			return ctx.Err()
		}
		prompts := req.Steering()
		if err := emitPrompts(prompts); err != nil {
			return err
		}
		if len(prompts) > 0 && req.OnPrompts != nil {
			req.OnPrompts(Result{}, prompts)
		}
		return nil
	}
	retryAttempt := 0
	recoveryAttempted := false
	recoverContext := func(result Result) (bool, error) {
		if recoveryAttempted || req.RecoverContext == nil || ctx.Err() != nil || (req.PreserveStream && onText != nil && result.Text != "") {
			return false, nil
		}
		recovered, err := req.RecoverContext(ctx, result, req.MaxOutput)
		recoveryAttempted = recovered
		if recovered && err == nil && req.OnContextRetry != nil {
			err = req.OnContextRetry()
		}
		return recovered, err
	}
	for round := 0; ; round++ {
		if err := ctx.Err(); err != nil {
			return withToolTurns(Result{StopReason: "interrupted", Err: err, Usage: usageIfAny(gotUsage, total)})
		}
		wireRequest := req
		if req.ProjectContext != nil {
			wireRequest.Context = req.ProjectContext()
			wireRequest.Text, wireRequest.Images = "", nil
			wireRequest.InitialSteering, wireRequest.ToolTurns = nil, nil
		}
		if wireRequest.BlockImages {
			wireRequest = withoutRequestImages(wireRequest)
		}
		result := sendOnce(ctx, wireRequest, onText)
		accumulate(result.Usage)
		for i := range result.ToolCalls {
			if result.ToolCalls[i].ID == "" {
				result.ToolCalls[i].ID = fmt.Sprintf("call_%d_%d", round+1, i+1)
			}
		}
		if err := emit(piAssistantMessage(req, result)); err != nil {
			return failed(err)
		}
		if ctx.Err() == nil && req.Retry != nil && retryAttempt < req.Retry.MaxRetries && (!req.PreserveStream || onText == nil || result.Text == "") && isRetryable(result) {
			retryAttempt++
			delay := req.Retry.delay(retryAttempt)
			if req.OnRetry != nil {
				if err := req.OnRetry(retryAttempt, req.Retry.MaxRetries, delay); err != nil {
					return failed(err)
				}
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return withToolTurns(Result{StopReason: "interrupted", Err: ctx.Err(), Usage: usageIfAny(gotUsage, total)})
			case <-timer.C:
			}
			if err := resumeSteering(); err != nil {
				return failed(err)
			}
			continue
		}
		retryAttempt = 0
		truncatedTools := result.StopReason == "max_tokens" && len(result.ToolCalls) > 0
		if !truncatedTools {
			recovered, err := recoverContext(result)
			if err != nil {
				return failed(err)
			}
			if recovered {
				if err := resumeSteering(); err != nil {
					return failed(err)
				}
				continue
			}
		}
		if result.Err != nil || result.StopReason == "error" || result.StopReason == "interrupted" || ctx.Err() != nil {
			if gotUsage {
				result.Usage = &total
			}
			return withToolTurns(result)
		}

		if !truncatedTools && (result.StopReason != "tool_use" || len(result.ToolCalls) == 0 || !req.hasToolHandler()) {
			prompts := nextPrompts(req, false)
			if len(prompts) == 0 && req.BeforeSettle != nil {
				if err := req.BeforeSettle(ctx); err != nil {
					return failed(err)
				}
				if ctx.Err() != nil {
					return withToolTurns(Result{Text: result.Text, StopReason: "interrupted", Err: ctx.Err(), Usage: usageIfAny(gotUsage, total)})
				}
				prompts = nextPrompts(req, false)
			}
			if len(prompts) == 0 {
				if gotUsage {
					result.Usage = &total
				}
				return withToolTurns(result)
			}
			if req.PrepareNextTurn != nil {
				if err := req.PrepareNextTurn(ctx); err != nil {
					return failed(err)
				}
			}
			if err := emitPrompts(prompts); err != nil {
				return failed(err)
			}
			req.ToolTurns = append(req.ToolTurns, ToolTurn{Text: result.Text, Following: prompts})
			if req.OnPrompts != nil {
				req.OnPrompts(result, prompts)
			}
			req.ToolChoice = "auto"
			continue
		}
		turn := ToolTurn{
			Text:         result.Text,
			Calls:        make([]ToolCall, len(result.ToolCalls)),
			Results:      make(map[string]string, len(result.ToolCalls)),
			ResultImages: make(map[string][]Image),
		}
		execTool := func(c ToolCall) (ToolOutput, error) {
			if req.ToolRichHandlerWithUpdates != nil {
				return req.ToolRichHandlerWithUpdates(ctx, c, func(out ToolOutput) {
					if req.OnToolUpdate != nil {
						req.OnToolUpdate(c, out)
					}
				})
			}
			if req.ToolRichHandler != nil {
				return req.ToolRichHandler(ctx, c)
			}
			text, err := req.ToolHandler(ctx, c)
			return ToolOutput{Text: text}, err
		}
		copy(turn.Calls, result.ToolCalls)
		definitions := make(map[string]ToolDefinition, len(req.Tools))
		for _, tool := range req.Tools {
			definitions[tool.Name] = tool
		}
		serial := req.SerialTools || slices.ContainsFunc(turn.Calls, func(call ToolCall) bool {
			return definitions[call.Name].Sequential
		})
		toolErrors := make(map[string]bool, len(turn.Calls))
		toolDetails := make(map[string]json.RawMessage)
		finish := func(call ToolCall, elapsed time.Duration, out ToolOutput, err error) {
			if req.OnToolResult != nil {
				req.OnToolResult(call, elapsed, out, err)
			}
			if err != nil {
				toolErrors[call.ID] = true
				text := "Tool error: " + safeToolError(err)
				if out.Text != "" {
					text += "\n" + out.Text
				}
				out = ToolOutput{Text: text}
			}
			turn.Results[call.ID] = out.Text
			if len(out.Details) > 0 {
				toolDetails[call.ID] = out.Details
			}
			if len(out.Images) > 0 {
				turn.ResultImages[call.ID] = out.Images
			}
		}
		prepare := func(call ToolCall) bool {
			if req.OnToolCall != nil {
				req.OnToolCall(call)
			}
			var err error
			switch {
			case truncatedTools:
				err = fmt.Errorf("tool call %q was not executed: the response hit the output token limit, so its arguments may be truncated. Re-issue the tool call with complete arguments", call.Name)
			case ctx.Err() != nil:
				err = ctx.Err()
			default:
				if _, ok := definitions[call.Name]; !ok {
					err = fmt.Errorf("unsupported tool %s", call.Name)
				}
			}
			if err != nil {
				finish(call, 0, ToolOutput{}, err)
			}
			return err == nil
		}
		emitResult := func(call ToolCall) error {
			message := piToolResult(call, turn.Results[call.ID], turn.ResultImages[call.ID], toolErrors[call.ID])
			message.Details = toolDetails[call.ID]
			return emit(message)
		}
		if serial {
			for _, call := range turn.Calls {
				if prepare(call) {
					started := time.Now()
					out, err := execTool(call)
					finish(call, time.Since(started), out, err)
				}
				if err := emitResult(call); err != nil {
					return failed(err)
				}
			}
		} else {
			var runnable []ToolCall
			for _, call := range turn.Calls {
				if prepare(call) {
					runnable = append(runnable, call)
				}
			}
			type toolRunResult struct {
				call    ToolCall
				out     ToolOutput
				err     error
				elapsed time.Duration
			}
			results := make(chan toolRunResult, len(runnable))
			for _, call := range runnable {
				go func() {
					started := time.Now()
					var out ToolOutput
					err := ctx.Err()
					if err == nil {
						out, err = execTool(call)
					}
					results <- toolRunResult{call: call, out: out, err: err, elapsed: time.Since(started)}
				}()
			}
			for range runnable {
				r := <-results
				finish(r.call, r.elapsed, r.out, r.err)
			}
			for _, call := range turn.Calls {
				if err := emitResult(call); err != nil {
					return failed(err)
				}
			}
		}
		toolTurns = append(toolTurns, turn)
		if err := ctx.Err(); err != nil {
			return withToolTurns(Result{StopReason: "interrupted", Err: err, Usage: usageIfAny(gotUsage, total)})
		}
		if truncatedTools {
			recovered, err := recoverContext(result)
			if err != nil {
				return failed(err)
			}
			if recovered {
				if err := resumeSteering(); err != nil {
					return failed(err)
				}
				req.ToolChoice = "auto"
				continue
			}
		}
		turn.Following = nextPrompts(req, true)
		if req.PrepareNextTurn != nil {
			if err := req.PrepareNextTurn(ctx); err != nil {
				return failed(err)
			}
			if len(turn.Following) == 0 {
				turn.Following = nextPrompts(req, true)
			}
		}
		if err := emitPrompts(turn.Following); err != nil {
			return failed(err)
		}
		req.ToolTurns = append(req.ToolTurns, turn)
		toolTurns[len(toolTurns)-1] = turn
		if len(turn.Following) > 0 && req.OnPrompts != nil {
			req.OnPrompts(Result{}, turn.Following)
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

// nextPrompts gives steering priority at each completed assistant/tool boundary.
func nextPrompts(req Request, hasMoreTools bool) []Prompt {
	if req.Steering != nil {
		if prompts := req.Steering(); len(prompts) > 0 {
			return prompts
		}
	}
	if !hasMoreTools && req.FollowUp != nil {
		return req.FollowUp()
	}
	return nil
}
