package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

func clearProviderEnv(t *testing.T) {
	t.Helper()
	for _, p := range providers {
		t.Setenv(p.KeyEnv, "")
		t.Setenv(p.BaseEnv, "")
	}
}

func TestProviderCredentialsStayAtConfiguredEndpoint(t *testing.T) {
	clearProviderEnv(t)
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer example-test-key" {
			t.Error("missing authentication")
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, "{\"data\":[{\"id\":\"example-model\"}]}")
			return
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if _, exists := payload["max_tokens"]; exists {
			t.Error("default app ceiling sent to cloud")
		}
		if _, exists := payload["reasoning_effort"]; exists {
			t.Error("unsupported off effort sent to cloud")
		}
		fmt.Fprint(w, "{\"choices\":[{\"message\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}")
	}))
	defer server.Close()
	t.Setenv("OPENAI_API_KEY", "example-test-key")
	t.Setenv("OPENAI_BASE_URL", server.URL+"/v1")
	detected := AvailableProviders()
	if len(detected) != 1 || detected[0].Name != "OpenAI" {
		t.Fatalf("providers=%+v", detected)
	}
	b := NewOpenAI(detected[0].Endpoint, false)
	models, err := b.ListModels(context.Background())
	if err != nil || len(models) != 1 || models[0] != "example-model" {
		t.Fatalf("models=%v err=%v", models, err)
	}
	result := b.Send(context.Background(), Request{Model: "example-model", Text: "hi", MaxOutput: 0, Thinking: ThinkingOff}, nil)
	if result.Err != nil || result.Text != "hello" || calls != 2 {
		t.Fatalf("result=%+v calls=%d", result, calls)
	}
	other := NewOpenAI(server.URL+"/another/chat/completions", false)
	if other.apiKey != "" {
		t.Fatal("credential attached to an unrelated path")
	}
	t.Setenv("OPENAI_BASE_URL", "https://user:secret@example.com/v1")
	if len(AvailableProviders()) != 0 {
		t.Fatal("invalid URL accepted")
	}
}

func TestProviderErrorDoesNotExposeKey(t *testing.T) {
	clearProviderEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, "private-test-key")
	}))
	defer server.Close()
	t.Setenv("DEEPSEEK_API_KEY", "private-test-key")
	t.Setenv("DEEPSEEK_BASE_URL", server.URL)
	b := NewOpenAI(server.URL+"/chat/completions", false)
	result := b.Send(context.Background(), Request{Model: "deepseek-chat", Text: "hi", MaxOutput: 32}, nil)
	if result.Err == nil || strings.Contains(result.Err.Error(), "private-test-key") {
		t.Fatalf("unsafe error: %v", result.Err)
	}
}

func TestAnthropicNativeProtocol(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			clearProviderEnv(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-api-key") != "anthropic-test-key" || r.Header.Get("anthropic-version") == "" || r.Header.Get("Authorization") != "" {
					t.Error("incorrect native authentication")
				}
				if r.URL.Path == "/v1/models" {
					if r.URL.Query().Get("after_id") == "first" {
						fmt.Fprint(w, "{\"data\":[{\"id\":\"second\"}],\"has_more\":false}")
						return
					}
					fmt.Fprint(w, "{\"data\":[{\"id\":\"first\"}],\"has_more\":true,\"last_id\":\"first\"}")
					return
				}
				if r.URL.Path != "/v1/messages" {
					t.Errorf("path=%s", r.URL.Path)
				}
				var payload struct {
					System   string
					Stream   bool
					Messages []struct{ Content json.RawMessage }
				}
				if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.System != "test" || payload.Stream != stream || !strings.Contains(string(payload.Messages[len(payload.Messages)-1].Content), "base64") {
					t.Error("invalid native payload")
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":0}}}\n\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
				} else {
					fmt.Fprint(w, "{\"type\":\"message\",\"content\":[{\"type\":\"text\",\"text\":\"hello\"}],\"stop_reason\":\"end_turn\",\"usage\":{\"input_tokens\":4,\"output_tokens\":2}}")
				}
			}))
			defer server.Close()
			t.Setenv("ANTHROPIC_API_KEY", "anthropic-test-key")
			t.Setenv("ANTHROPIC_BASE_URL", server.URL+"/v1")
			b := NewOpenAI(server.URL+"/v1/chat/completions", stream)
			models, err := b.ListModels(context.Background())
			if err != nil || len(models) != 2 {
				t.Fatalf("models=%v err=%v", models, err)
			}
			var delivered strings.Builder
			result := b.Send(context.Background(), Request{Model: "first", Text: "hi", System: "test", MaxOutput: 32, Images: []Image{{Data: []byte("image"), Format: "png", Width: 1, Height: 1}}}, func(text string) { delivered.WriteString(text) })
			if result.Err != nil || result.Text != "hello" || delivered.String() != "hello" || result.Usage == nil || result.Usage.TotalTokens != 6 {
				t.Fatalf("result=%+v", result)
			}
		})
	}
}

func TestSharedProviderEndpointUsesFirstAvailableCredential(t *testing.T) {
	clearProviderEnv(t)
	endpoint := "https://gateway.example/v1/chat/completions"
	t.Setenv("ANTHROPIC_BASE_URL", "https://gateway.example/v1")
	t.Setenv("OPENAI_BASE_URL", "https://gateway.example/v1")
	t.Setenv("OPENAI_API_KEY", "openai-test-key")
	provider, ok := ProviderForEndpoint(endpoint)
	if !ok || provider.Name != "OpenAI" {
		t.Fatalf("provider=%+v ok=%v", provider, ok)
	}
	t.Setenv("ANTHROPIC_API_KEY", "anthropic-test-key")
	available := AvailableProviders()
	if len(available) != 1 || available[0].Name != "Anthropic" {
		t.Fatalf("ambiguous discovery=%+v", available)
	}
}

func TestAnthropicDefaultUsesAdvertisedOutputLimit(t *testing.T) {
	clearProviderEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models/claude-example":
			fmt.Fprint(w, "{\"max_tokens\":64000}")
		case "/v1/messages":
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["max_tokens"] != float64(64000) {
				t.Errorf("expected advertised output limit, got %v (%v)", payload["max_tokens"], err)
			}
			fmt.Fprint(w, "{\"type\":\"message\",\"content\":[{\"type\":\"text\",\"text\":\"ok\"}],\"stop_reason\":\"end_turn\"}")
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	t.Setenv("ANTHROPIC_BASE_URL", server.URL+"/v1")
	b := NewOpenAI(server.URL+"/v1/chat/completions", false)
	if result := b.Send(context.Background(), Request{Model: "claude-example", Text: "test"}, nil); result.Err != nil || result.Text != "ok" {
		t.Fatalf("unexpected response: %+v", result)
	}
}

func TestAnthropicReplaysPiThinkingForSameModel(t *testing.T) {
	clearProviderEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model    string
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Messages) != 3 {
			t.Errorf("unexpected messages: %+v (%v)", payload, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var blocks []anthropicBlock
		if err := json.Unmarshal(payload.Messages[1].Content, &blocks); err != nil {
			t.Error(err)
		}
		if payload.Model == "claude-fixture" {
			if len(blocks) != 3 || blocks[0].Type != "thinking" || blocks[0].Thinking == nil || *blocks[0].Thinking != "thinking text" || blocks[0].Signature != "signed-value" || blocks[1].Type != "redacted_thinking" || blocks[1].Data != "encrypted-value" || blocks[2].Text != "prior answer" {
				t.Errorf("signed Anthropic blocks not replayed in order: %+v", blocks)
			}
		} else if len(blocks) != 1 || blocks[0].Text != "prior answer" {
			t.Errorf("thinking crossed model boundary: %+v", blocks)
		}
		fmt.Fprint(w, "{\"type\":\"message\",\"content\":[{\"type\":\"thinking\",\"thinking\":\"new thought\",\"signature\":\"new signature\"},{\"type\":\"text\",\"text\":\"ok\"}],\"stop_reason\":\"end_turn\"}")
	}))
	defer server.Close()
	t.Setenv("ANTHROPIC_BASE_URL", server.URL+"/v1")
	backend := NewOpenAI(server.URL+"/v1/chat/completions", false)
	assistant := pimsg.Message{Role: pimsg.RoleAssistant, API: "anthropic-messages", Provider: "anthropic", Model: "claude-fixture", StopReason: pimsg.StopStop}
	assistant.SetContentBlocks([]pimsg.Content{
		{Type: pimsg.BlockThinking, Thinking: "thinking text", ThinkingSignature: "signed-value"},
		{Type: pimsg.BlockThinking, Redacted: true, ThinkingSignature: "encrypted-value"},
		{Type: pimsg.BlockText, Text: "prior answer"},
	})
	for _, model := range []string{"claude-fixture", "claude-other"} {
		var persisted pimsg.Message
		var visible strings.Builder
		result := backend.Send(context.Background(), Request{
			Model: model, Text: "continue", MaxOutput: 128,
			Context: []pimsg.Message{PiUserMessage(Prompt{Text: "first question"}), assistant},
			OnMessage: func(message pimsg.Message) error {
				if message.Role == pimsg.RoleAssistant {
					persisted = message
				}
				return nil
			},
		}, func(text string) { visible.WriteString(text) })
		if result.Err != nil || result.Text != "ok" {
			t.Fatalf("model %s: %+v", model, result)
		}
		blocks := persisted.ContentBlocks()
		if visible.String() != "ok" || persisted.Provider != "anthropic" || len(blocks) != 2 || blocks[0].Thinking != "new thought" || blocks[0].ThinkingSignature != "new signature" {
			t.Fatalf("thinking not preserved from response: %+v", persisted)
		}
	}
}
