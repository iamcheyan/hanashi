package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// LocalOllama reports whether this endpoint supports Ollama model management.
func (b *OpenAI) LocalOllama() bool {
	return isOllamaEndpoint(b.endpoint) && b.endpoint.EscapedPath() == "/v1/chat/completions"
}

func (b *OpenAI) modelRequest(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	if b.endpoint == nil || b.client == nil {
		return nil, errEndpoint
	}
	u := *b.endpoint
	u.Path, u.RawPath = path, ""
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, errEndpoint
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.apiKey != "" {
		b.authenticate(req)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("cannot reach model service; check that Ollama or the configured endpoint is running")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, errors.New("model service rejected the request; check the endpoint and model name")
	}
	return resp, nil
}

// ListModels reads installed Ollama models or the compatible API's model list.
func (b *OpenAI) ListModels(ctx context.Context) ([]string, error) {
	if b.endpoint == nil {
		return nil, errEndpoint
	}
	if b.anthropic {
		return b.listAnthropicModels(ctx)
	}
	path := strings.TrimSuffix(b.endpoint.Path, "/chat/completions") + "/models"
	if b.LocalOllama() {
		path = "/api/tags"
	}
	resp, err := b.modelRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return nil, errOAReply
	}
	var list struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &list) != nil {
		return nil, errOAReply
	}
	var models []string
	if b.LocalOllama() {
		if list.Models == nil {
			return nil, errOAReply
		}
		for _, m := range list.Models {
			models = append(models, m.Name)
		}
	} else {
		if list.Data == nil {
			return nil, errOAReply
		}
		for _, m := range list.Data {
			models = append(models, m.ID)
		}
	}
	for _, id := range models {
		if len(id) > 2048 || !modelID.MatchString(id) {
			return nil, errOAReply
		}
	}
	return models, nil
}

// ModelPullProgress describes the current Ollama layer or preparation phase.
type ModelPullProgress struct {
	Status    string
	Digest    string
	Completed int64
	Total     int64
}

// PullModel uses Ollama's streaming download API. A completed stream must report success.
func (b *OpenAI) PullModel(ctx context.Context, model string, progress func(ModelPullProgress)) error {
	if !b.LocalOllama() {
		return errors.New("model downloads require a local Ollama endpoint")
	}
	if len(model) > 2048 || !modelID.MatchString(model) {
		return errModel
	}
	body, _ := json.Marshal(map[string]any{"model": model, "stream": true})
	resp, err := b.modelRequest(ctx, http.MethodPost, "/api/pull", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var event struct {
			Digest    string `json:"digest"`
			Status    string `json:"status"`
			Error     string `json:"error"`
			Total     int64  `json:"total"`
			Completed int64  `json:"completed"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			return errOAReply
		}
		if event.Error != "" {
			return errors.New("Ollama model download failed; check the model tag, network and disk space")
		}
		if event.Status == "success" {
			return nil
		}
		if progress != nil && event.Total >= 0 && event.Completed >= 0 && event.Completed <= event.Total {
			progress(ModelPullProgress{Status: event.Status, Digest: event.Digest, Completed: event.Completed, Total: event.Total})
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("model download interrupted; select the model again to resume")
}
