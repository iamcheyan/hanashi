package chat

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

func TestQueueSteeringPrecedesFollowUpAfterToolBatch(t *testing.T) {
	ctx := context.Background()
	var events []string
	var steering, followUp []Prompt
	next := func(queue *[]Prompt) []Prompt {
		if len(*queue) == 0 {
			return nil
		}
		item := (*queue)[:1]
		*queue = (*queue)[1:]
		return item
	}
	rounds := 0
	result := runToolLoop(ctx, Request{
		SerialTools: true,
		Tools:       []ToolDefinition{{Name: "read"}},
		Steering:    func() []Prompt { return next(&steering) },
		FollowUp:    func() []Prompt { return next(&followUp) },
		OnPrompts:   func(_ Result, prompts []Prompt) { events = append(events, prompts[0].Text) },
		ToolHandler: func(_ context.Context, call ToolCall) (string, error) {
			events = append(events, call.ID)
			if call.ID == "first" {
				followUp = append(followUp, Prompt{Text: "follow-up"})
				steering = append(steering, Prompt{Text: "steering"})
			}
			return "read", nil
		},
	}, nil, func(_ context.Context, req Request, _ func(string)) Result {
		rounds++
		if rounds == 1 {
			return Result{StopReason: "tool_use", ToolCalls: []ToolCall{{Name: "read", ID: "first"}, {Name: "read", ID: "second"}}}
		}
		payload, err := openAIPayload(req, false)
		if err != nil {
			t.Fatal(err)
		}
		messages := payload.Messages
		if rounds == 2 {
			if messages[len(messages)-1].Content != "steering" {
				t.Fatalf("steering missing at boundary: %#v", messages)
			}
			events = append(events, "steered answer")
		} else {
			if messages[len(messages)-1].Content != "follow-up" || messages[len(messages)-2].Content != "answer" {
				t.Fatalf("follow-up context order: %#v", messages)
			}
			events = append(events, "follow-up answer")
		}
		return Result{Text: "answer", StopReason: "stop", Usage: &Usage{InputTokens: 1, OutputTokens: 2}}
	})
	want := []string{"first", "second", "steering", "steered answer", "follow-up", "follow-up answer"}
	if !reflect.DeepEqual(events, want) || result.Err != nil || result.Usage.InputTokens != 2 {
		t.Fatalf("events=%v result=%+v", events, result)
	}
}

func TestQueueRetainsMessagesAfterErrorOrCancellation(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "cancel"}[canceled], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			polls := 0
			result := runToolLoop(ctx, Request{
				Steering: func() []Prompt { polls++; return nil },
				FollowUp: func() []Prompt { t.Fatal("follow-up consumed after failure"); return nil },
			}, nil, func(context.Context, Request, func(string)) Result {
				if canceled {
					cancel()
					return Result{StopReason: "interrupted"}
				}
				return Result{Err: errors.New("failure"), StopReason: "error"}
			})
			if polls != 1 || result.StopReason == "stop" {
				t.Fatalf("polls=%d result=%+v", polls, result)
			}
		})
	}
}

func TestQueueWithoutToolsUsesSuccessiveAssistantContext(t *testing.T) {
	rounds := 0
	result := runToolLoop(context.Background(), Request{FollowUp: func() []Prompt {
		if rounds == 1 {
			return []Prompt{{Text: "next"}}
		}
		return nil
	}}, nil, func(_ context.Context, req Request, _ func(string)) Result {
		rounds++
		if rounds == 2 && (len(req.ToolTurns) != 1 || req.ToolTurns[0].Text != "first") {
			t.Fatal("lost previous assistant")
		}
		return Result{Text: "first", StopReason: "stop"}
	})
	if rounds != 2 || result.Err != nil {
		t.Fatalf("rounds=%d result=%+v", rounds, result)
	}
}

func TestSteeringQueuedWhilePreparingNextToolTurn(t *testing.T) {
	var steering []Prompt
	rounds := 0
	result := runToolLoop(context.Background(), Request{
		Text:        "start",
		Tools:       []ToolDefinition{{Name: "read"}},
		ToolHandler: func(context.Context, ToolCall) (string, error) { return "result", nil },
		Steering: func() []Prompt {
			pending := steering
			steering = nil
			return pending
		},
		PrepareNextTurn: func(context.Context) error {
			steering = []Prompt{{Text: "queued during preparation"}}
			return nil
		},
	}, nil, func(_ context.Context, req Request, _ func(string)) Result {
		rounds++
		if rounds == 1 {
			return Result{StopReason: "tool_use", ToolCalls: []ToolCall{{Name: "read", ID: "call-1"}}}
		}
		if len(req.ToolTurns) != 1 || !reflect.DeepEqual(req.ToolTurns[0].Following, []Prompt{{Text: "queued during preparation"}}) {
			t.Fatalf("steering missing from the next request: %+v", req.ToolTurns)
		}
		return Result{StopReason: "stop"}
	})
	if result.Err != nil || rounds != 2 {
		t.Fatalf("rounds=%d result=%+v", rounds, result)
	}
}

func TestPiToolLoadoutIsSavedAsSystemPatch(t *testing.T) {
	var contextMessages []pimsg.Message
	request := Request{
		Text:           "question",
		Tools:          []ToolDefinition{{Name: "read", Description: "Read files", Parameters: map[string]any{"type": "object"}}},
		ProjectContext: func() []pimsg.Message { return contextMessages },
		OnMessage: func(message pimsg.Message) error {
			contextMessages = append(contextMessages, message)
			return nil
		},
	}
	result := runToolLoop(context.Background(), request, nil, func(_ context.Context, request Request, _ func(string)) Result {
		if len(request.Context) != 2 || request.Context[0].Role != pimsg.RoleSystem || request.Context[1].Role != pimsg.RoleUser {
			t.Fatalf("expected system loadout before user prompt: %+v", request.Context)
		}
		if len(request.Context[0].ToolsAdded) != 1 || request.Context[0].ToolsAdded[0].Name != "read" {
			t.Fatalf("Pi tool declaration missing: %+v", request.Context[0])
		}
		return Result{Text: "answer", StopReason: "stop"}
	})
	if result.Err != nil {
		t.Fatal(result.Err)
	}
}

func TestQueueAcceptsSteeringDuringSettlement(t *testing.T) {
	var steering []Prompt
	rounds := 0
	result := runToolLoop(context.Background(), Request{
		Text: "start",
		Steering: func() []Prompt {
			pending := steering
			steering = nil
			return pending
		},
		BeforeSettle: func(context.Context) error {
			if rounds == 1 {
				steering = append(steering, Prompt{Text: "queued while compacting"})
			}
			return nil
		},
	}, nil, func(_ context.Context, req Request, _ func(string)) Result {
		rounds++
		if rounds == 2 && (len(req.ToolTurns) != 1 || len(req.ToolTurns[0].Following) != 1 || req.ToolTurns[0].Following[0].Text != "queued while compacting") {
			t.Fatalf("steering missing after settling compaction: %+v", req.ToolTurns)
		}
		return Result{StopReason: "stop", Text: "answer"}
	})
	if rounds != 2 || result.Err != nil {
		t.Fatalf("rounds=%d result=%+v", rounds, result)
	}
}
