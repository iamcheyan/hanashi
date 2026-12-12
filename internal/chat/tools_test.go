package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

func TestOpenAIToolLoopHandlesMissingIDAndContinuesThroughManyRounds(t *testing.T) {
	t.Run("stop reason with tool call and empty id", func(t *testing.T) {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			var payload struct {
				Messages []struct {
					Role       string `json:"role"`
					Content    any    `json:"content"`
					ToolCallID string `json:"tool_call_id"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			w.Header().Set("Content-Type", "text/event-stream")
			if calls == 1 {
				// Local model returns finish_reason="stop" with tool_calls and empty id.
				fmt.Fprint(w,
					"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"type\":\"function\",\"function\":{\"name\":\"ls\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"stop\"}]}\n\n"+
						"data: [DONE]\n\n")
				return
			}
			if len(payload.Messages) != 3 || payload.Messages[2].Role != "tool" || payload.Messages[2].ToolCallID == "" {
				t.Errorf("expected synthesized tool_call_id in follow-up: %+v", payload.Messages)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Found README.md.\"},\"finish_reason\":\"stop\"}]}\n\n"+"data: [DONE]\n\n")
		}))
		defer server.Close()

		b := NewOpenAI(server.URL+"/v1/chat/completions", true)
		got := b.Send(context.Background(), Request{
			Model: "qwen",
			Text:  "list files",
			Tools: []ToolDefinition{{Name: "ls", Parameters: map[string]any{"type": "object"}}},
			ToolHandler: func(context.Context, ToolCall) (string, error) {
				return "README.md\n", nil
			},
			MaxOutput: 128,
		}, nil)
		if got.Err != nil || got.StopReason != "end_turn" || got.Text != "Found README.md." || calls != 2 {
			t.Fatalf("calls=%d result=%+v", calls, got)
		}
		if len(got.ToolTurns) != 1 || len(got.ToolTurns[0].Calls) != 1 || got.ToolTurns[0].Calls[0].Name != "ls" || got.ToolTurns[0].Calls[0].Arguments != "{}" || got.ToolTurns[0].Results[got.ToolTurns[0].Calls[0].ID] != "README.md\n" {
			t.Fatalf("tool trace was not returned: %+v", got.ToolTurns)
		}
	})

	t.Run("continues past former round and call limits", func(t *testing.T) {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Content-Type", "text/event-stream")
			if calls <= 28 {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c%d\",\"type\":\"function\",\"function\":{\"name\":\"ls\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n"+"data: [DONE]\n\n", calls)
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Summary from gathered files.\"},\"finish_reason\":\"stop\"}]}\n\n"+"data: [DONE]\n\n")
		}))
		defer server.Close()

		b := NewOpenAI(server.URL+"/v1/chat/completions", true)
		got := b.Send(context.Background(), Request{
			Model: "qwen",
			Text:  "inspect everything",
			Tools: []ToolDefinition{{Name: "ls", Parameters: map[string]any{"type": "object"}}},
			ToolHandler: func(context.Context, ToolCall) (string, error) {
				return "a.go\n", nil
			},
			MaxOutput: 128,
		}, nil)
		if got.Err != nil || got.StopReason != "end_turn" || got.Text != "Summary from gathered files." || calls != 29 {
			t.Fatalf("calls=%d result=%+v", calls, got)
		}
	})
}

func TestAnthropicToolLoopStreamsAndReturnsResult(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var payload struct {
			Tools    []anthropicTool `json:"tools"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls == 1 {
			if len(payload.Tools) != 1 || payload.Tools[0].Name != "read" {
				t.Errorf("expected Anthropic tool declaration, got %+v", payload.Tools)
			}
			fmt.Fprint(w,
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":0,\"cache_read_input_tokens\":5}}}\n\n"+
					"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"read\",\"input\":{}}}\n\n"+
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"README.md\\\"}\"}}\n\n"+
					"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":12}}\n\n"+
					"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		if len(payload.Messages) != 3 || !strings.Contains(string(payload.Messages[2].Content), "tool_result") || !strings.Contains(string(payload.Messages[2].Content), "hello hoshi") {
			t.Errorf("follow-up missing tool_result: %+v", payload.Messages)
		}
		fmt.Fprint(w,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20,\"output_tokens\":0}}}\n\n"+
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Done reading.\"}}\n\n"+
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":6}}\n\n"+
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()

	b := NewOpenAI(server.URL+"/v1/chat/completions", true)
	b.anthropic = true
	b.apiKey = "test-key"

	got := b.Send(context.Background(), Request{
		Model: "claude-sonnet-4-5",
		Text:  "read readme",
		Tools: []ToolDefinition{{Name: "read", Description: "Read file", Parameters: map[string]any{"type": "object"}}},
		ToolHandler: func(_ context.Context, call ToolCall) (string, error) {
			if call.ID != "toolu_1" || call.Name != "read" || call.Arguments != `{"path":"README.md"}` {
				t.Fatalf("unexpected tool call: %+v", call)
			}
			return "hello hoshi", nil
		},
		MaxOutput: 128,
	}, nil)
	if got.Err != nil || got.StopReason != "end_turn" || got.Text != "Done reading." || calls != 2 {
		t.Fatalf("calls=%d result=%+v", calls, got)
	}
	if got.Usage == nil || got.Usage.CacheReadTokens != 5 || got.Usage.InputTokens != 30 || got.Usage.OutputTokens != 18 {
		t.Fatalf("unexpected usage: %+v", got.Usage)
	}
}

func TestBedrockToolLoopStreamsAndReturnsResult(t *testing.T) {
	calls := 0
	b := NewBedrock("", "")
	b.client = func(_ context.Context, input *bedrockruntime.ConverseStreamInput) (*bedrockruntime.ConverseStreamEventStream, error) {
		calls++
		if input.ToolConfig == nil || len(input.ToolConfig.Tools) != 2 {
			t.Errorf("call %d expected 1 tool + 1 cachePoint in ToolConfig: %+v", calls, input.ToolConfig)
		}
		if calls == 1 {
			r := sdkEvents(nil,
				&types.ConverseStreamOutputMemberContentBlockStart{Value: types.ContentBlockStartEvent{
					ContentBlockIndex: aws.Int32(0),
					Start: &types.ContentBlockStartMemberToolUse{Value: types.ToolUseBlockStart{
						ToolUseId: aws.String("br_1"),
						Name:      aws.String("grep"),
					}},
				}},
				&types.ConverseStreamOutputMemberContentBlockDelta{Value: types.ContentBlockDeltaEvent{
					ContentBlockIndex: aws.Int32(0),
					Delta:             &types.ContentBlockDeltaMemberToolUse{Value: types.ToolUseBlockDelta{Input: aws.String(`{"pattern":"main"}`)}},
				}},
				&types.ConverseStreamOutputMemberMessageStop{Value: types.MessageStopEvent{StopReason: types.StopReasonToolUse}},
				&types.ConverseStreamOutputMemberMetadata{Value: types.ConverseStreamMetadataEvent{Usage: &types.TokenUsage{InputTokens: aws.Int32(10), OutputTokens: aws.Int32(5), TotalTokens: aws.Int32(15)}}},
			)
			return sdkStream(r), nil
		}
		if len(input.Messages) != 3 || input.Messages[1].Role != types.ConversationRoleAssistant || input.Messages[2].Role != types.ConversationRoleUser {
			t.Errorf("follow-up missing tool turn messages: %+v", input.Messages)
		}
		r := sdkEvents(nil,
			sdkText("Found main in cmd/hoshi/main.go."),
			&types.ConverseStreamOutputMemberMessageStop{Value: types.MessageStopEvent{StopReason: types.StopReasonEndTurn}},
			&types.ConverseStreamOutputMemberMetadata{Value: types.ConverseStreamMetadataEvent{Usage: &types.TokenUsage{InputTokens: aws.Int32(25), OutputTokens: aws.Int32(8), TotalTokens: aws.Int32(33)}}},
		)
		return sdkStream(r), nil
	}

	got := b.Send(context.Background(), Request{
		Model: "us.anthropic.claude-sonnet-4-5-20250929-v1:0",
		Text:  "where is main",
		Tools: []ToolDefinition{{Name: "grep", Description: "Search", Parameters: map[string]any{"type": "object"}}},
		ToolHandler: func(_ context.Context, call ToolCall) (string, error) {
			if call.ID != "br_1" || call.Name != "grep" || call.Arguments != `{"pattern":"main"}` {
				t.Fatalf("unexpected bedrock tool call: %+v", call)
			}
			return "cmd/hoshi/main.go:28:func main()", nil
		},
		MaxOutput: 128,
	}, nil)
	if got.Err != nil || got.StopReason != "end_turn" || got.Text != "Found main in cmd/hoshi/main.go." || calls != 2 {
		t.Fatalf("calls=%d result=%+v", calls, got)
	}
	if got.Usage == nil || got.Usage.InputTokens != 35 || got.Usage.OutputTokens != 13 {
		t.Fatalf("unexpected usage: %+v", got.Usage)
	}
}

func TestThinkStripperStreamsCleanTextAndSuppressesSplitTags(t *testing.T) {
	var streamed []string
	ts := newThinkStripper(func(s string) { streamed = append(streamed, s) })
	for _, chunk := range []string{"<th", "ink>hidden reasoning", "</th", "ink>\n\n", "Hello", " world", "!"} {
		ts.Write(chunk)
	}
	ts.Flush()
	if got := strings.Join(streamed, ""); got != "Hello world!" {
		t.Fatalf("streamed = %q, want %q", got, "Hello world!")
	}
	if len(streamed) < 3 {
		t.Fatalf("expected incremental streaming chunks, got %q", streamed)
	}

	// Normal response without <think> emits from the very first chunk.
	streamed = nil
	ts = newThinkStripper(func(s string) { streamed = append(streamed, s) })
	ts.Write("First")
	if len(streamed) != 1 || streamed[0] != "First" {
		t.Fatalf("expected immediate first chunk emission, got %q", streamed)
	}
	ts.Write(" second")
	ts.Flush()
	if got := strings.Join(streamed, ""); got != "First second" {
		t.Fatalf("got %q", got)
	}
}

func TestRunToolLoopExecutesParallelToolCalls(t *testing.T) {
	calls := 0
	b := NewBedrock("", "")
	b.client = func(_ context.Context, input *bedrockruntime.ConverseStreamInput) (*bedrockruntime.ConverseStreamEventStream, error) {
		calls++
		if calls == 1 {
			r := sdkEvents(nil,
				&types.ConverseStreamOutputMemberContentBlockStart{Value: types.ContentBlockStartEvent{
					ContentBlockIndex: aws.Int32(0),
					Start:             &types.ContentBlockStartMemberToolUse{Value: types.ToolUseBlockStart{ToolUseId: aws.String("c1"), Name: aws.String("read")}},
				}},
				&types.ConverseStreamOutputMemberContentBlockDelta{Value: types.ContentBlockDeltaEvent{
					ContentBlockIndex: aws.Int32(0),
					Delta:             &types.ContentBlockDeltaMemberToolUse{Value: types.ToolUseBlockDelta{Input: aws.String(`{"path":"a.go"}`)}},
				}},
				&types.ConverseStreamOutputMemberContentBlockStart{Value: types.ContentBlockStartEvent{
					ContentBlockIndex: aws.Int32(1),
					Start:             &types.ContentBlockStartMemberToolUse{Value: types.ToolUseBlockStart{ToolUseId: aws.String("c2"), Name: aws.String("read")}},
				}},
				&types.ConverseStreamOutputMemberContentBlockDelta{Value: types.ContentBlockDeltaEvent{
					ContentBlockIndex: aws.Int32(1),
					Delta:             &types.ContentBlockDeltaMemberToolUse{Value: types.ToolUseBlockDelta{Input: aws.String(`{"path":"b.go"}`)}},
				}},
				&types.ConverseStreamOutputMemberMessageStop{Value: types.MessageStopEvent{StopReason: types.StopReasonToolUse}},
			)
			return sdkStream(r), nil
		}
		r := sdkEvents(nil,
			sdkText("Read both files."),
			&types.ConverseStreamOutputMemberMessageStop{Value: types.MessageStopEvent{StopReason: types.StopReasonEndTurn}},
		)
		return sdkStream(r), nil
	}

	got := b.Send(context.Background(), Request{
		Model: "us.amazon.nova-lite-v1:0",
		Text:  "read a and b",
		Tools: []ToolDefinition{{Name: "read", Parameters: map[string]any{"type": "object"}}},
		ToolHandler: func(_ context.Context, call ToolCall) (string, error) {
			return "content:" + call.ID, nil
		},
		MaxOutput: 64,
	}, nil)
	if got.Err != nil || got.Text != "Read both files." || calls != 2 {
		t.Fatalf("calls=%d result=%+v", calls, got)
	}
}

func TestRunToolLoopReturnsCompletedToolsWhenInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	secondStarted := make(chan struct{})
	tools := []ToolDefinition{{Name: "read", Parameters: map[string]any{"type": "object"}}}
	result := runToolLoop(ctx, Request{
		Tools: tools,
		ToolHandler: func(_ context.Context, call ToolCall) (string, error) {
			if call.ID == "c1" {
				<-secondStarted
				cancel()
			} else {
				close(secondStarted)
			}
			return "result:" + call.ID, nil
		},
	}, nil, func(context.Context, Request, func(string)) Result {
		return Result{StopReason: "tool_use", ToolCalls: []ToolCall{
			{ID: "c1", Name: "read", Arguments: "{\"path\":\"a\"}"},
			{ID: "c2", Name: "read", Arguments: "{\"path\":\"b\"}"},
		}}
	})
	if result.StopReason != "interrupted" || len(result.ToolTurns) != 1 {
		t.Fatalf("interrupted result lost tool round: %+v", result)
	}
	for _, id := range []string{"c1", "c2"} {
		if got := result.ToolTurns[0].Results[id]; got != "result:"+id {
			t.Errorf("tool %s result = %q", id, got)
		}
	}
}

func TestOpenAIAnthropicAndBedrockRichToolImageResults(t *testing.T) {
	sampleImg := Image{Data: []byte{0x89, 0x50, 0x4e, 0x47}, Format: "png", Width: 8, Height: 8, Name: "shot.png"}

	t.Run("openai", func(t *testing.T) {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			var payload struct {
				Messages []struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			w.Header().Set("Content-Type", "text/event-stream")
			if calls == 1 {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"/tmp/shot.png\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			if len(payload.Messages) != 4 || payload.Messages[3].Role != "user" || !strings.Contains(string(payload.Messages[3].Content), "data:image/png;base64,") {
				t.Errorf("expected follow-up user image message on OpenAI, got %+v", payload.Messages)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Looks good.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer server.Close()
		b := NewOpenAI(server.URL+"/v1/chat/completions", true)
		got := b.Send(context.Background(), Request{
			Model: "vision",
			Text:  "check image",
			Tools: []ToolDefinition{{Name: "read", Parameters: map[string]any{"type": "object"}}},
			ToolRichHandler: func(context.Context, ToolCall) (ToolOutput, error) {
				return ToolOutput{Text: "Image: shot.png", Images: []Image{sampleImg}}, nil
			},
			MaxOutput: 64,
		}, nil)
		if got.Err != nil || got.Text != "Looks good." {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("bedrock", func(t *testing.T) {
		calls := 0
		b := NewBedrock("", "")
		b.client = func(_ context.Context, input *bedrockruntime.ConverseStreamInput) (*bedrockruntime.ConverseStreamEventStream, error) {
			calls++
			if calls == 1 {
				r := sdkEvents(nil,
					&types.ConverseStreamOutputMemberContentBlockStart{Value: types.ContentBlockStartEvent{
						ContentBlockIndex: aws.Int32(0),
						Start:             &types.ContentBlockStartMemberToolUse{Value: types.ToolUseBlockStart{ToolUseId: aws.String("b1"), Name: aws.String("read")}},
					}},
					&types.ConverseStreamOutputMemberMessageStop{Value: types.MessageStopEvent{StopReason: types.StopReasonToolUse}},
				)
				return sdkStream(r), nil
			}
			tr := input.Messages[2].Content[0].(*types.ContentBlockMemberToolResult).Value
			if len(tr.Content) != 2 {
				t.Errorf("expected text + image in Bedrock ToolResultBlock, got %d blocks", len(tr.Content))
			}
			r := sdkEvents(nil,
				sdkText("Described image."),
				&types.ConverseStreamOutputMemberMessageStop{Value: types.MessageStopEvent{StopReason: types.StopReasonEndTurn}},
			)
			return sdkStream(r), nil
		}
		got := b.Send(context.Background(), Request{
			Model: "us.amazon.nova-lite-v1:0",
			Text:  "check image",
			Tools: []ToolDefinition{{Name: "read", Parameters: map[string]any{"type": "object"}}},
			ToolRichHandler: func(context.Context, ToolCall) (ToolOutput, error) {
				return ToolOutput{Text: "Image: shot.png", Images: []Image{sampleImg}}, nil
			},
			MaxOutput: 64,
		}, nil)
		if got.Err != nil || got.Text != "Described image." {
			t.Fatalf("got %+v", got)
		}
	})
}
