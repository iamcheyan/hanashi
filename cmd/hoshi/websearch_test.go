package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func TestWebSearchProvidersEcoGatingAndToolExposure(t *testing.T) {
	t.Setenv("TEST_SEARCH_KEY", "secret")
	servers := map[string]*httptest.Server{
		"tavily": httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Query string `json:"query"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Query != "go release" || r.Header.Get("Authorization") != "Bearer secret" {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"title": "Go Releases", "url": "https://go.dev/dl/", "content": "Latest Go release notes"}}})
		})),
		"brave": httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Subscription-Token") != "secret" || r.URL.Query().Get("q") != "go release" {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"web": map[string]any{"results": []map[string]any{{"title": "Go Releases", "url": "https://go.dev/dl/", "description": "Latest Go release notes"}}}})
		})),
		"searxng": httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("q") != "go release" || r.URL.Query().Get("format") != "json" {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"title": "Go Releases", "url": "https://go.dev/dl/", "content": "Latest Go release notes"}}})
		})),
	}
	defer func() {
		for _, server := range servers {
			server.Close()
		}
	}()

	for provider, server := range servers {
		t.Run(provider, func(t *testing.T) {
			var requests atomic.Int32
			server.Config.Handler = countRequests(server.Config.Handler, &requests)
			var out bytes.Buffer
			a := &app{
				cfg: store.Settings{
					Search: store.SearchSettings{
						Enabled:    true,
						Provider:   provider,
						Endpoint:   server.URL + "/search",
						APIKeyEnv:  "TEST_SEARCH_KEY",
						MaxResults: 3,
						Timeout:    5 * time.Second,
					},
				},
				out:  &out,
				lang: "en",
			}
			got, err := a.runWebSearch(context.Background(), `{"query":"go release"}`)
			if err != nil || !strings.Contains(got, "Go Releases") || !strings.Contains(got, "https://go.dev/dl/") {
				t.Fatalf("search result: %q, %v", got, err)
			}
			before := requests.Load()
			a.cfg.Eco = true
			if _, err := a.runWebSearch(context.Background(), `{"query":"go release"}`); err == nil {
				t.Fatal("web search must fail in eco mode")
			}
			if after := requests.Load(); after != before {
				t.Fatalf("eco mode made search requests: %d -> %d", before, after)
			}
		})
	}
}

func countRequests(next http.Handler, count *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		next.ServeHTTP(w, r)
	}
}

func TestWebSearchToolExposureFollowsEco(t *testing.T) {
	backend := &toolCapableTestBackend{}
	var out bytes.Buffer
	a := &app{
		cfg: store.Settings{
			Provider:  "openai",
			MaxInput:  100000,
			MaxOutput: 1024,
			Tools:     true,
			Search: store.SearchSettings{
				Enabled:    true,
				Provider:   "tavily",
				Endpoint:   "https://api.tavily.com/search",
				APIKeyEnv:  "TEST_SEARCH_KEY",
				MaxResults: 5,
				Timeout:    5 * time.Second,
			},
		},
		session: store.Session{ID: "0123456789abcdef0123456789abcdef", Model: "test"},
		backend: backend,
		out:     &out,
		lang:    "en",
	}
	a.dispatch([]terminal.Part{{Text: "hello"}})
	if len(backend.requests) != 1 || !requestHasTool(backend.requests[0], "web_search") {
		t.Fatalf("normal mode should expose web_search: %+v", backend.requests)
	}
	a.command("/eco on")
	a.dispatch([]terminal.Part{{Text: "hello again"}})
	if len(backend.requests) != 2 || requestHasTool(backend.requests[1], "web_search") {
		t.Fatalf("eco mode must not expose web_search: %+v", backend.requests[1])
	}
}
