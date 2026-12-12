package chat

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRetryPreservesCompletedToolBatch(t *testing.T) {
	calls, toolRuns, retries := 0, 0, 0
	req := Request{
		Retry: &RetryPolicy{MaxRetries: 3},
		Tools: []ToolDefinition{{Name: "read"}},
		ToolHandler: func(context.Context, ToolCall) (string, error) {
			toolRuns++
			return "content", nil
		},
		OnRetry: func(attempt, limit int, delay time.Duration) error {
			retries++
			if attempt != 1 || limit != 3 || delay != 0 {
				t.Fatalf("unexpected retry %d/%d after %s", attempt, limit, delay)
			}
			return nil
		},
	}
	result := runToolLoop(context.Background(), req, nil, func(_ context.Context, req Request, _ func(string)) Result {
		calls++
		if calls == 1 {
			return Result{StopReason: "tool_use", ToolCalls: []ToolCall{{ID: "read-1", Name: "read"}}}
		}
		if len(req.ToolTurns) != 1 || req.ToolTurns[0].Results["read-1"] != "content" {
			t.Fatal("completed tool result missing from the request")
		}
		if calls == 2 {
			return Result{StopReason: "error", Err: providerHTTPError("OpenAI-compatible", 503, openAIRejection{})}
		}
		return Result{StopReason: "stop", Text: "done"}
	})
	if result.Err != nil || result.Text != "done" || calls != 3 || toolRuns != 1 || retries != 1 {
		t.Fatalf("result=%+v calls=%d tool runs=%d retries=%d", result, calls, toolRuns, retries)
	}
}

func TestRetryCancellationAndProviderLimits(t *testing.T) {
	for _, reason := range []error{
		providerHTTPError("OpenAI-compatible", 429, openAIRejection{Code: "insufficient_quota"}),
		errors.New("HTTP 500: prompt is too long"),
		errors.New("HTTP 401"),
	} {
		if isRetryable(Result{StopReason: "error", Err: reason}) {
			t.Fatalf("unexpected retry for %v", reason)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	result := runToolLoop(ctx, Request{
		Retry: DefaultRetryPolicy(),
		OnRetry: func(_, _ int, delay time.Duration) error {
			if delay != 2*time.Second {
				t.Fatalf("first delay = %s", delay)
			}
			cancel()
			return nil
		},
	}, nil, func(context.Context, Request, func(string)) Result {
		calls++
		return Result{Err: errors.New("HTTP 503"), StopReason: "error"}
	})
	if calls != 1 || result.StopReason != "interrupted" || !errors.Is(result.Err, context.Canceled) {
		t.Fatalf("calls=%d, result=%+v", calls, result)
	}
}

func TestContextOverflowRecoveryRunsOnceThenContinues(t *testing.T) {
	calls, recoveries := 0, 0
	result := runToolLoop(context.Background(), Request{
		Text: "continue after compaction",
		RecoverContext: func(context.Context, Result, int) (bool, error) {
			recoveries++
			return true, nil
		},
	}, nil, func(context.Context, Request, func(string)) Result {
		calls++
		if calls == 1 {
			return Result{StopReason: "error", Err: errors.New("context window was exceeded")}
		}
		return Result{StopReason: "stop", Text: "recovered"}
	})
	if result.Err != nil || result.Text != "recovered" || calls != 2 || recoveries != 1 {
		t.Fatalf("calls=%d recoveries=%d result=%+v", calls, recoveries, result)
	}
}
