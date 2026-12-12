package chat

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

func TestSerialToolsPreserveOrderAndErrorOutput(t *testing.T) {
	var order []string
	req := Request{SerialTools: true, Tools: []ToolDefinition{{Name: "write"}, {Name: "read"}}, ToolHandler: func(_ context.Context, c ToolCall) (string, error) {
		order = append(order, c.Name)
		if c.Name == "read" {
			return "compiler diagnostic", errors.New("exit status 7")
		}
		return "written", nil
	}}
	rounds := 0
	result := runToolLoop(context.Background(), req, nil, func(_ context.Context, r Request, _ func(string)) Result {
		rounds++
		if rounds == 1 {
			return Result{StopReason: "tool_use", ToolCalls: []ToolCall{{ID: "w", Name: "write"}, {ID: "r", Name: "read"}}}
		}
		got := r.ToolTurns[0].Results["r"]
		if !strings.Contains(got, "exit status 7") || !strings.Contains(got, "compiler diagnostic") {
			t.Errorf("lost error output: %q", got)
		}
		return Result{StopReason: "end_turn", Text: "done"}
	})
	if result.Err != nil || !reflect.DeepEqual(order, []string{"write", "read"}) {
		t.Fatalf("order=%v result=%+v", order, result)
	}
}

func TestSequentialToolSerializesEntireBatch(t *testing.T) {
	var events []string
	var responses int
	result := runToolLoop(context.Background(), Request{
		Tools:      []ToolDefinition{{Name: "read"}, {Name: "write", Sequential: true}},
		OnToolCall: func(call ToolCall) { events = append(events, "start:"+call.Name) },
		OnToolResult: func(call ToolCall, _ time.Duration, _ ToolOutput, _ error) {
			events = append(events, "end:"+call.Name)
		},
		OnMessage: func(message pimsg.Message) error {
			if message.Role == pimsg.RoleToolResult {
				events = append(events, "persist:"+message.ToolName)
			}
			return nil
		},
		ToolHandler: func(_ context.Context, call ToolCall) (string, error) {
			return call.Name, nil
		},
	}, nil, func(context.Context, Request, func(string)) Result {
		responses++
		if responses == 1 {
			return Result{StopReason: "tool_use", ToolCalls: []ToolCall{{ID: "r", Name: "read"}, {ID: "w", Name: "write"}}}
		}
		return Result{StopReason: "stop", Text: "done"}
	})
	want := []string{"start:read", "end:read", "persist:read", "start:write", "end:write", "persist:write"}
	if result.Err != nil || !reflect.DeepEqual(events, want) {
		t.Fatalf("events=%v result=%+v", events, result)
	}
}
