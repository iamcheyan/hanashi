package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const completionPath = "/v1/chat/completions"

func TestOpenAISSEVisionAndUsage(t *testing.T) {
	var payload []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != completionPath || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Content-Type") != "application/json" || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			t.Error("unexpected method, path, or headers")
		}
		var err error
		payload, err = io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprint(w, "\xef\xbb\xbf: heartbeat\r\n\r\n"+
			"data: {\"choices\":[\r\ndata: {\"delta\":{\"content\":\"hello\",\"reasoning_content\":\"ignored\"}}]}\r\n\r\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\" world\"},\"finish_reason\":\"stop\"},{\"delta\":{\"content\":\"ignored choice\"}}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":3,\"total_tokens\":3}}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":false,\"completion_tokens\":3,\"total_tokens\":3}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer server.Close()
	req := Request{Model: "vision:latest", Text: "now", System: "system", MaxOutput: 42,
		History: []Pair{{"past", "reply"}}, Images: []Image{{[]byte{1, 2}, "png", 10, 20, "private filename"}}}
	var chunks []string
	got := NewOpenAI(server.URL+completionPath, true).Send(context.Background(), req, func(s string) { chunks = append(chunks, s) })
	if got.Err != nil || got.StopReason != "end_turn" || got.Text != "hello world" || !reflect.DeepEqual(chunks, []string{"hello", " world"}) || got.Usage == nil || *got.Usage != (Usage{InputTokens: 0, OutputTokens: 3, TotalTokens: 3}) {
		t.Fatalf("result=%+v, chunks=%q", got, chunks)
	}
	var actual, want any
	expected := `{"model":"vision:latest","messages":[{"role":"system","content":"system"},{"role":"user","content":"past"},{"role":"assistant","content":"reply"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AQI="}},{"type":"text","text":"now"}]}],"max_tokens":42,"stream":true,"stream_options":{"include_usage":true}}`
	if json.Unmarshal(payload, &actual) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(actual, want) {
		t.Fatalf("unexpected request payload: %s", payload)
	}
}

func TestOpenAISplitsCachedPromptTokensLikePi(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":4,"total_tokens":104,"prompt_tokens_details":{"cached_tokens":80,"cache_write_tokens":5}}}`)
	}))
	defer server.Close()
	got := NewOpenAI(server.URL+completionPath, false).Send(context.Background(), Request{Model: "m", Text: "hi", MaxOutput: 8}, nil)
	if got.Err != nil || got.Usage == nil || got.Usage.InputTokens != 100 || got.Usage.CacheReadTokens != 80 || got.Usage.CacheWriteTokens != 5 || !got.Usage.PromptIncludesCache {
		t.Fatalf("%+v", got)
	}
	if got.Usage.UncachedInput() != 15 || got.Usage.ContextTokens() != 104 {
		t.Fatalf("split=%d context=%d", got.Usage.UncachedInput(), got.Usage.ContextTokens())
	}
}

func TestOpenAIAddsOllamaThinkFlagOnlyForLocalOllama(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		want     bool
	}{
		{"http://localhost:11434/v1/chat/completions", true},
		{"http://127.0.0.1:11434/v1/chat/completions", true},
		{"http://[::1]:11434/v1/chat/completions", true},
		{"http://localhost:8080/v1/chat/completions", false},
		{"https://localhost:11434/v1/chat/completions", false},
		{"https://example.com/v1/chat/completions", false},
	} {
		b := NewOpenAI(tc.endpoint, false)
		req := Request{Model: "qwen3:4b", Text: "hi", MaxOutput: 16, Thinking: ThinkingOff}
		payload, err := openAIPayload(req, false, isOllamaEndpoint(b.endpoint))
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(encoded, &wire); err != nil {
			t.Fatal(err)
		}
		got, exists := wire["think"]
		if tc.want && (!exists || got != false) || !tc.want && exists {
			t.Errorf("endpoint %q serialized think=%v (present=%t), want Ollama=%t", tc.endpoint, got, exists, tc.want)
		}
	}
}

func TestStripThinkingText(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"tagged", "<think>private</think>\nanswer", "answer"},
		{"legacy closing tag", "private reasoning\n</think>\nanswer", "answer"},
		{"multiple blocks", "<think>a</think>x<think>b</think>y", "xy"},
		{"no tags", "answer", "answer"},
		{"unclosed", "<think>private", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripThinkingText(tc.input); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpenAIThinkingInContentIsHidden(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if _, ok := payload["think"]; ok {
			t.Fatal("Ollama-specific think flag leaked to a non-Ollama endpoint")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"private reasoning\n</think>\nvisible answer"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	var chunks strings.Builder
	got := NewOpenAI(server.URL+completionPath, false).Send(context.Background(), Request{Model: "qwen3:4b", Text: "hi", MaxOutput: 64, Thinking: ThinkingOff}, func(s string) { chunks.WriteString(s) })
	if got.Err != nil || got.Text != "visible answer" || chunks.Len() != 0 {
		t.Fatalf("result=%+v, streamed=%q", got, chunks.String())
	}
}

func TestOpenAIReadTimeoutAllowsSlowVision(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stream      bool
		wait        time.Duration
		wantTimeout bool
	}{
		{"wait for response headers", false, 2 * time.Second, false},
		{"wait between stream chunks", true, 2 * time.Second, false},
		{"bounded wait for response headers", false, 30 * time.Millisecond, true},
		{"bounded wait between stream chunks", true, 30 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return
				}
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
					w.(http.Flusher).Flush()
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(120 * time.Millisecond):
				}
				if tc.stream {
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" complete\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				} else {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"choices":[{"message":{"content":"complete"},"finish_reason":"stop"}]}`)
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := Request{Model: "qwen3-vl:4b", Text: "describe", MaxOutput: 64,
				Images: []Image{{Data: []byte{1, 2}, Format: "png", Width: 32, Height: 32}}}
			got := NewOpenAIWithReadTimeout(server.URL+completionPath, tc.stream, tc.wait).Send(ctx, req, nil)
			want := "complete"
			if tc.stream {
				want = "partial complete"
			}
			if tc.wantTimeout {
				want = ""
				if tc.stream {
					want = "partial"
				}
				if !errors.Is(got.Err, errOATimeout) || !strings.Contains(got.Err.Error(), "--response-timeout") {
					t.Fatalf("expected timeout with help, got %+v", got)
				}
			} else if got.Err != nil || got.StopReason != "end_turn" {
				t.Fatalf("slow response failed: %+v", got)
			}
			if got.Text != want || calls.Load() != 1 {
				t.Fatalf("unexpected result or retry: %+v, calls=%d", got, calls.Load())
			}
		})
	}
}

func TestOpenAIJSON(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request map[string]any
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request["stream"] != stream || (request["stream_options"] != nil) != stream {
					t.Error("unexpected stream options")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"choices":[{"message":{"content":"text","reasoning":"private"},"finish_reason":"length"}],"usage":{"prompt_tokens":2,"completion_tokens":4,"total_tokens":6}}`)
			}))
			defer server.Close()
			got := NewOpenAI(server.URL+completionPath, stream).Send(context.Background(), Request{Model: "m", Text: "x", MaxOutput: 1}, nil)
			if got.Err != nil || got.StopReason != "max_tokens" || got.Text != "text" || got.Usage == nil || *got.Usage != (Usage{InputTokens: 2, OutputTokens: 4, TotalTokens: 6}) {
				t.Fatalf("result=%+v", got)
			}
		})
	}
}

func TestOpenAIRejectsUnsafeEndpointsAndRedirects(t *testing.T) {
	req := Request{Model: "m", Text: "private prompt", MaxOutput: 1}
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+completionPath, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	for _, endpoint := range []string{target.URL, target.URL + completionPath + "?private", target.URL + completionPath + "#private", strings.Replace(target.URL, "://", "://user:private@", 1) + completionPath, "http://example.invalid" + completionPath, redirect.URL + completionPath} {
		got := NewOpenAI(endpoint, false).Send(context.Background(), req, nil)
		if got.Err == nil || got.StopReason != "error" || strings.Contains(got.Err.Error(), "private") {
			t.Fatalf("unexpected result: %+v", got)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("disallowed request reached target")
	}
}

func TestOpenAISingleLineEventsAreDeliveredBeforeBlankLine(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	chunks := make(chan string, 1)
	done := make(chan error, 1)
	var reply reply
	var reason string
	go func() {
		done <- readOpenAISSE(context.Background(), &io.LimitedReader{R: reader, N: maxResponse + 1}, func(raw []byte) error {
			return readOpenAIEvent(raw, true, &reply, &reason, func(text string) { chunks <- text })
		})
	}()
	if _, err := io.WriteString(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-chunks:
		if got != "first" {
			t.Fatalf("chunk = %q, want first", got)
		}
	case <-time.After(time.Second):
		t.Fatal("stream parser waited for a blank-line delimiter before delivering the token")
	}
	_, _ = io.WriteString(writer, "data: [DONE]\n\n")
	_ = writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestOpenAISSEFailurePreservesPartialReply(t *testing.T) {
	for _, tc := range []struct{ name, suffix, stop string }{
		{"missing done", "", "error"},
		{"service error", "data: {\"error\":{\"message\":\"private\"}}\n\n", "error"},
		{"unknown stop", "data: {\"choices\":[{\"finish_reason\":\"private\"}]}\n\ndata: [DONE]\n\n", "error"},
		{"tool stop", "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":\"private\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", "tool_use"},
		{"limit", ":" + strings.Repeat("x", 8<<20), "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"part\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1,\"total_tokens\":3}}\n\n")
				w.(http.Flusher).Flush()
				fmt.Fprint(w, tc.suffix)
			}))
			defer server.Close()
			got := NewOpenAI(server.URL+completionPath, true).Send(context.Background(), Request{Model: "m", Text: "x", MaxOutput: 1}, nil)
			if got.Err == nil || strings.Contains(got.Err.Error(), "private") || got.StopReason != tc.stop || got.Text != "part" || got.Usage == nil || *got.Usage != (Usage{InputTokens: 2, OutputTokens: 1, TotalTokens: 3}) {
				t.Fatalf("result=%+v", got)
			}
		})
	}
}

func TestOpenAISSECancelClosesResponse(t *testing.T) {
	closed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"part\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(closed)
		case <-time.After(3 * time.Second):
			t.Error("handler did not observe disconnect")
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got := NewOpenAI(server.URL+completionPath, true).Send(ctx, Request{Model: "m", Text: "x", MaxOutput: 1}, func(string) { cancel() })
	if got.StopReason != "interrupted" || !errors.Is(got.Err, context.Canceled) || got.Text != "part" {
		t.Fatalf("result=%+v", got)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not observe disconnect")
	}
}

type ollamaTestTransport func(*http.Request) (*http.Response, error)

func (f ollamaTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestListLocalOllamaModels(t *testing.T) {
	b := NewOpenAI("http://127.0.0.1:11434"+completionPath, true)
	b.client.Transport = ollamaTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/tags" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"models":[{"name":"qwen3:4b"},{"name":"llama3.2:latest"}]}`)),
		}, nil
	})
	models, err := b.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"qwen3:4b", "llama3.2:latest"}
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("models=%v, want %v", models, want)
	}
}

func TestLocalQwen4BThinkingSelectsWeights(t *testing.T) {
	for _, tc := range []struct {
		mode          Thinking
		model, effort string
	}{
		{ThinkingOff, qwen4BInstruct, ""},
		{ThinkingOn, "qwen3:4b", "low"},
		{ThinkingAuto, "qwen3:4b", ""},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			b := NewOpenAI("http://127.0.0.1:11434"+completionPath, true)
			b.client.Transport = ollamaTestTransport(func(r *http.Request) (*http.Response, error) {
				var payload oaPayload
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if payload.Model != tc.model || payload.ReasoningEffort != tc.effort || payload.Think != nil || !payload.Stream {
					t.Fatalf("unexpected request: %+v", payload)
				}
				return &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n" +
						"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")),
				}, nil
			})
			var streamed strings.Builder
			got := b.Send(context.Background(), Request{Model: "qwen3:4b", Text: "hi", Thinking: tc.mode, MaxOutput: 64}, func(s string) { streamed.WriteString(s) })
			if got.Err != nil || got.Text != "answer" || streamed.String() != "answer" {
				t.Fatalf("result=%+v, streamed=%q", got, streamed.String())
			}
		})
	}
}

func TestLocalQwen4BInstructMustBeInstalled(t *testing.T) {
	b := NewOpenAI("http://127.0.0.1:11434"+completionPath, true)
	calls := 0
	b.client.Transport = ollamaTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	got := b.Send(context.Background(), Request{Model: "qwen3:4b", Text: "hi", Thinking: ThinkingOff, MaxOutput: 64}, nil)
	if calls != 1 || got.Err == nil || !strings.Contains(got.Err.Error(), "ollama pull qwen3:4b-instruct") {
		t.Fatalf("calls=%d, result=%+v", calls, got)
	}
}

func TestOpenAIToolCallLoopStreamsAndReturnsToolResult(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var payload struct {
			Tools      []map[string]any `json:"tools"`
			ToolChoice string           `json:"tool_choice"`
			Messages   []struct {
				Role       string `json:"role"`
				ToolCallID string `json:"tool_call_id"`
				ToolCalls  []struct {
					ID string `json:"id"`
				} `json:"tool_calls"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls == 1 {
			if len(payload.Tools) != 1 || len(payload.Messages) != 1 || payload.ToolChoice != "required" {
				t.Errorf("first request omitted tool schema or initial user message: %+v", payload)
			}
			fmt.Fprint(w,
				"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"\"}}]}}]}\n\n"+
					"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"README.md\\\"}\"}}]},\"finish_reason\":null}]}\n\n"+
					"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		if calls != 2 || len(payload.Tools) != 1 || payload.ToolChoice != "auto" || len(payload.Messages) != 3 || payload.Messages[1].Role != "assistant" || payload.Messages[1].ToolCalls[0].ID != "call-1" || payload.Messages[2].Role != "tool" || payload.Messages[2].ToolCallID != "call-1" || payload.Messages[2].Content != "README heading: hoshi" {
			t.Errorf("follow-up request did not include assistant call and tool result: %+v", payload)
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"The heading is hoshi.\"},\"finish_reason\":null}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	b := NewOpenAI(server.URL+completionPath, true)
	toolCalls := 0
	req := Request{
		Model: "qwen-test", Text: "What is in README?", MaxOutput: 64,
		Tools:      []ToolDefinition{{Name: "read_file", Description: "Read a workspace file", Parameters: map[string]any{"type": "object"}}},
		ToolChoice: "required",
		ToolHandler: func(_ context.Context, call ToolCall) (string, error) {
			toolCalls++
			if call.ID != "call-1" || call.Name != "read_file" || call.Arguments != `{"path":"README.md"}` {
				t.Fatalf("unexpected tool call: %+v", call)
			}
			return "README heading: hoshi", nil
		},
	}
	got := b.Send(context.Background(), req, nil)
	if calls != 2 || toolCalls != 1 || got.Err != nil || got.StopReason != "end_turn" || got.Text != "The heading is hoshi." {
		t.Fatalf("requests=%d tool calls=%d result=%+v", calls, toolCalls, got)
	}
}

func TestOpenAICompatibleRejectedOptionalParameter(t *testing.T) {
	for _, tc := range []struct {
		code, param string
		thinking    Thinking
		wantRetry   bool
	}{
		{"unsupported_parameter", "reasoning_effort", ThinkingOff, true},
		{"unknown_parameter", "stream_options", ThinkingAuto, true},
		{"unsupported_parameter", "reasoning_effort", ThinkingOn, false},
		{"invalid_request", "reasoning_effort", ThinkingOff, false},
	} {
		t.Run(tc.code+"/"+tc.param+"/"+string(tc.thinking), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var wire map[string]any
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Error(err)
				}
				if _, ok := wire["max_tokens"]; ok || wire["stream"] != true {
					t.Errorf("unexpected default output cap or stream flag: %v", wire)
				}
				if calls.Add(1) == 1 {
					if _, ok := wire[tc.param]; !ok {
						t.Errorf("first request omitted %s", tc.param)
					}
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprintf(w, "{\"error\":{\"code\":%q,\"param\":%q,\"message\":\"private\"}}", tc.code, tc.param)
					return
				}
				if _, ok := wire[tc.param]; ok {
					t.Errorf("retried with rejected parameter %s", tc.param)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			var streamed strings.Builder
			req := Request{Model: "mlx-community/Qwen4-35B-A3B-6bit", Text: "hi", MaxOutput: 256000, Thinking: tc.thinking}
			got := NewOpenAI(server.URL+completionPath, true).Send(context.Background(), req, func(s string) { streamed.WriteString(s) })
			if tc.wantRetry {
				if calls.Load() != 2 || got.Err != nil || got.Text != "OK" || streamed.String() != "OK" {
					t.Fatalf("calls=%d, result=%+v, streamed=%q", calls.Load(), got, streamed.String())
				}
			} else if calls.Load() != 1 || got.Err == nil || strings.Contains(got.Err.Error(), "private") {
				t.Fatalf("calls=%d, result=%+v", calls.Load(), got)
			}
		})
	}
}
