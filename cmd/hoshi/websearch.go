package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
)

const (
	webSearchToolSchemaBudget = 180
	webSearchMaxResponseBytes = 4 << 20
	webSearchSnippetChars     = 600
	webSearchMaxChars         = 6000
)

var webSearchTool = chat.ToolDefinition{
	Name:        "web_search",
	Description: "Search the public web for current information, documentation, or facts not present in local files. Returns titles, URLs, and short snippets. Use web_search only when local files cannot answer the question. Not available in /eco mode.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "Search query"},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum results (defaults to search.max_results)"},
		},
		"required": []string{"query"},
	},
}

type webSearchArgs struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

type webSearchResult struct {
	Title   string
	URL     string
	Snippet string
}

func (a *app) webSearchAvailable() bool {
	return a.cfg.Search.Enabled && !a.cfg.Eco
}

func (a *app) runWebSearch(ctx context.Context, rawArgs string) (string, error) {
	if a.cfg.Eco {
		return "", errors.New("web_search is disabled in /eco mode")
	}
	if !a.cfg.Search.Enabled {
		return "", errors.New("web search is not configured")
	}
	var args webSearchArgs
	if err := decodeToolArgs(rawArgs, &args); err != nil {
		return "", errors.New("web_search expects a query and optional limit")
	}
	args.Query = strings.TrimSpace(args.Query)
	if args.Query == "" {
		return "", errors.New("web_search requires a non-empty query")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = a.cfg.Search.MaxResults
	}
	if limit > a.cfg.Search.MaxResults {
		limit = a.cfg.Search.MaxResults
	}
	if limit < 1 {
		limit = 1
	}
	timeout := a.cfg.Search.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var results []webSearchResult
	var err error
	switch a.cfg.Search.Provider {
	case "brave":
		results, err = a.searchBrave(reqCtx, args.Query, limit)
	case "tavily":
		results, err = a.searchTavily(reqCtx, args.Query, limit)
	case "searxng":
		results, err = a.searchSearXNG(reqCtx, args.Query, limit)
	default:
		return "", errors.New("unsupported web search provider")
	}
	if err != nil {
		return "", err
	}
	if len(results) == 0 {
		return fmt.Sprintf("No web results for %q.\n", args.Query), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Web results for %q (%s):\n", args.Query, a.cfg.Search.Provider)
	for i, result := range results {
		header := fmt.Sprintf("\n%d. %s\n   %s\n", i+1, truncateRunes(strings.TrimSpace(result.Title), 200), result.URL)
		if out.Len()+len(header) > webSearchMaxChars {
			out.WriteString("\n[truncated; narrow the query]\n")
			break
		}
		out.WriteString(header)
		snippet := strings.TrimSpace(result.Snippet)
		if snippet != "" {
			snippet = "   " + truncateRunes(snippet, webSearchSnippetChars) + "\n"
			if out.Len()+len(snippet) > webSearchMaxChars {
				out.WriteString("\n[truncated; narrow the query]\n")
				break
			}
			out.WriteString(snippet)
		}
	}
	return out.String(), nil
}

func (a *app) searchBrave(ctx context.Context, query string, limit int) ([]webSearchResult, error) {
	key := searchKey(a.cfg.Search.APIKeyEnv)
	if key == "" {
		return nil, fmt.Errorf("web search API key environment variable %s is not set", a.cfg.Search.APIKeyEnv)
	}
	u, err := url.Parse(a.cfg.Search.Endpoint)
	if err != nil {
		return nil, errors.New("invalid search endpoint")
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("count", fmt.Sprintf("%d", limit))
	u.RawQuery = q.Encode()
	body, err := fetchSearchJSON(ctx, http.MethodGet, u.String(), nil, map[string]string{
		"X-Subscription-Token": key,
		"Accept":               "application/json",
	})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Web struct {
			Results []struct {
				Title         string   `json:"title"`
				URL           string   `json:"url"`
				Description   string   `json:"description"`
				ExtraSnippets []string `json:"extra_snippets"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("invalid search response")
	}
	results := make([]webSearchResult, 0, len(payload.Web.Results))
	for _, item := range payload.Web.Results {
		snippet := strings.TrimSpace(item.Description)
		if len(item.ExtraSnippets) > 0 {
			snippet = strings.TrimSpace(snippet + " " + strings.Join(item.ExtraSnippets, " "))
		}
		results = append(results, webSearchResult{Title: item.Title, URL: item.URL, Snippet: snippet})
		if len(results) >= limit {
			break
		}
	}
	return results, nil
}

func (a *app) searchTavily(ctx context.Context, query string, limit int) ([]webSearchResult, error) {
	key := searchKey(a.cfg.Search.APIKeyEnv)
	if key == "" {
		return nil, fmt.Errorf("web search API key environment variable %s is not set", a.cfg.Search.APIKeyEnv)
	}
	payload, err := json.Marshal(map[string]any{
		"query":          query,
		"max_results":    limit,
		"search_depth":   "basic",
		"include_answer": false,
	})
	if err != nil {
		return nil, errors.New("cannot encode search request")
	}
	body, err := fetchSearchJSON(ctx, http.MethodPost, a.cfg.Search.Endpoint, payload, map[string]string{
		"Authorization": "Bearer " + key,
		"Content-Type":  "application/json",
	})
	if err != nil {
		return nil, err
	}
	var decoded struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, errors.New("invalid search response")
	}
	results := make([]webSearchResult, 0, len(decoded.Results))
	for _, item := range decoded.Results {
		results = append(results, webSearchResult{Title: item.Title, URL: item.URL, Snippet: item.Content})
		if len(results) >= limit {
			break
		}
	}
	return results, nil
}

func (a *app) searchSearXNG(ctx context.Context, query string, limit int) ([]webSearchResult, error) {
	u, err := url.Parse(a.cfg.Search.Endpoint)
	if err != nil {
		return nil, errors.New("invalid search endpoint")
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("format", "json")
	q.Set("pageno", "1")
	u.RawQuery = q.Encode()
	headers := map[string]string{"Accept": "application/json"}
	if key := searchKey(a.cfg.Search.APIKeyEnv); key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	body, err := fetchSearchJSON(ctx, http.MethodGet, u.String(), nil, headers)
	if err != nil {
		return nil, err
	}
	var decoded struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, errors.New("invalid search response")
	}
	results := make([]webSearchResult, 0, len(decoded.Results))
	for _, item := range decoded.Results {
		results = append(results, webSearchResult{Title: item.Title, URL: item.URL, Snippet: item.Content})
		if len(results) >= limit {
			break
		}
	}
	return results, nil
}

func searchKey(env string) string {
	if env == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv(env))
}

func fetchSearchJSON(ctx context.Context, method, endpoint string, payload []byte, headers map[string]string) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, errors.New("cannot create search request")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "hoshi/"+version)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("search endpoint is unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("search endpoint returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, webSearchMaxResponseBytes+1))
	if err != nil || len(data) > webSearchMaxResponseBytes {
		return nil, errors.New("cannot read search response")
	}
	return data, nil
}

func (a *app) showSearch() {
	if !a.cfg.Search.Enabled {
		a.line(a.tr("联网搜索：未启用（配置 [search] provider，或设置 TAVILY_API_KEY / BRAVE_API_KEY）", "Web search: off (configure [search] provider or set TAVILY_API_KEY / BRAVE_API_KEY)", "ウェブ検索：無効（[search] provider を設定するか TAVILY_API_KEY / BRAVE_API_KEY を設定）"))
		return
	}
	if a.cfg.Eco {
		a.line(a.tr("联网搜索：已配置，但 /eco on 已停用。", "Web search: configured, but /eco on disables it.", "ウェブ検索：設定済みですが /eco on により停止中です。"))
		return
	}
	a.line(a.tr("联网搜索：", "Web search: ", "ウェブ検索：") + a.cfg.Search.Provider + " · " + a.cfg.Search.Endpoint)
}
