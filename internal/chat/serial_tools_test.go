package chat

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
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
