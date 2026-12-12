package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	connectTimeout = 5 * time.Second
	ioTimeout      = 60 * time.Second
	// Local models can spend minutes loading weights and encoding an image.
	DefaultOpenAIReadTimeout = 5 * time.Minute
	maxResponse              = 8 << 20
)

var (
	errEndpoint       = errors.New("use a full /chat/completions endpoint without credentials, query or fragment; HTTP is permitted only on loopback")
	errOAReply        = errors.New("the OpenAI-compatible service returned an invalid reply")
	errOAIncomplete   = errors.New("the OpenAI-compatible reply did not complete with a recognized stop reason")
	errOALimit        = errors.New("the OpenAI-compatible reply exceeded the size limit")
	errOATimeout      = errors.New("connecting to or reading from the OpenAI-compatible service timed out")
	errOANetwork      = errors.New("OpenAI-compatible request failed; check the endpoint and network settings")
	errOAFilter       = errors.New("the OpenAI-compatible service's content filter blocked the reply")
	endpointAuthority = regexp.MustCompile(`^(\[[0-9a-fA-F:]+\]|[a-zA-Z0-9.-]+)(:[0-9]+)?$`)
)

type OpenAI struct {
	endpoint  *url.URL
	client    *http.Client
	stream    bool
	apiKey    string
	anthropic bool
}

// NewOpenAI uses an explicit endpoint and its registered environment credential.
// Invalid endpoints are reported as a safe error by Send, before any network I/O.
func NewOpenAI(endpoint string, stream bool) *OpenAI {
	return NewOpenAIWithReadTimeout(endpoint, stream, DefaultOpenAIReadTimeout)
}

// NewOpenAIWithReadTimeout bounds each period of waiting for response data,
// not the total request duration. Connect and write timeouts are unchanged.
func NewOpenAIWithReadTimeout(endpoint string, stream bool, readTimeout time.Duration) *OpenAI {
	if readTimeout <= 0 {
		readTimeout = DefaultOpenAIReadTimeout
	}
	u := parseEndpoint(endpoint)
	b := &OpenAI{endpoint: u, stream: stream}
	if p, ok := ProviderForEndpoint(endpoint); ok {
		b.apiKey = p.apiKey()
		b.anthropic = p.Name == "Anthropic"
	}
	if u == nil {
		return b
	}
	dialer := &net.Dialer{Timeout: connectTimeout}
	if u.Scheme == "http" {
		// Also verify the address selected by the resolver for localhost.
		dialer.ControlContext = func(_ context.Context, _, addr string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(addr)
			if err != nil || !net.ParseIP(host).IsLoopback() {
				return errEndpoint
			}
			return nil
		}
	}
	b.client = &http.Client{
		Transport: &http.Transport{
			DialContext:           dialWithReadTimeout(dialer, readTimeout),
			TLSHandshakeTimeout:   connectTimeout,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          8,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: time.Second,
			DisableCompression:    true,
		},
		CheckRedirect: noRedirect,
	}
	return b
}

func parseEndpoint(raw string) *url.URL {
	for _, r := range raw {
		if r < '!' || r > '~' || strings.ContainsRune(`\?#`, r) {
			return nil
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || !endpointAuthority.MatchString(u.Host) || !strings.HasSuffix(u.EscapedPath(), "/chat/completions") {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if strings.HasPrefix(u.Host, "[") && net.ParseIP(host) == nil {
		return nil
	}
	if rawPort := u.Port(); rawPort != "" {
		if port, err := strconv.ParseUint(rawPort, 10, 16); err != nil || port == 0 {
			return nil
		}
	}
	if u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")) {
		return u
	}
	return nil
}

// isOllamaEndpoint recognizes the standard local Ollama OpenAI-compatible API.
// The Ollama-specific think flag is deliberately omitted for other services.
func isOllamaEndpoint(u *url.URL) bool {
	if u == nil || u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	return (host == "localhost" || host == "127.0.0.1" || host == "::1") && port == "11434" && strings.HasSuffix(u.EscapedPath(), "/v1/chat/completions")
}

const qwen4BInstruct = "qwen3:4b-instruct"

// EffectiveModel reports which model will handle the request. Ollama's 4B
// Thinking-2507 weights cannot disable reasoning, so off selects Instruct-2507.
func (b *OpenAI) EffectiveModel(model string, thinking Thinking) string {
	if isOllamaEndpoint(b.endpoint) && thinking == ThinkingOff {
		switch model {
		case "qwen3:4b", "qwen3:4b-thinking", "qwen3:4b-thinking-2507-q4_K_M":
			return qwen4BInstruct
		}
	}
	return model
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type idleConn struct {
	net.Conn
	readTimeout time.Duration
}

func (c idleConn) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.readTimeout)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c idleConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(ioTimeout)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

func timedDial(dialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return dialWithReadTimeout(dialer, ioTimeout)
}

func dialWithReadTimeout(dialer *net.Dialer, readTimeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return idleConn{Conn: conn, readTimeout: readTimeout}, nil
	}
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    any          `json:"content,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
}

type oaToolCall struct {
	ID       string     `json:"id,omitempty"`
	Type     string     `json:"type"`
	Function oaFunction `json:"function"`
}

type oaFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaPart struct {
	Type  string            `json:"type"`
	Text  string            `json:"text,omitempty"`
	Image map[string]string `json:"image_url,omitempty"`
}

type oaPayload struct {
	Model           string           `json:"model"`
	Think           *bool            `json:"think,omitempty"`
	Messages        []oaMessage      `json:"messages"`
	Tools           []map[string]any `json:"tools,omitempty"`
	ToolChoice      string           `json:"tool_choice,omitempty"`
	MaxTokens       int              `json:"max_tokens,omitempty"`
	Stream          bool             `json:"stream"`
	StreamOptions   map[string]bool  `json:"stream_options,omitempty"`
	ReasoningEffort string           `json:"reasoning_effort,omitempty"`
}

func openAIPayload(req Request, stream bool, ollama ...bool) (oaPayload, error) {
	var err error
	req, err = withPiContext(req)
	if err != nil {
		return oaPayload{}, err
	}
	p := oaPayload{Model: req.Model, MaxTokens: req.MaxOutput, Stream: stream}
	switch req.Thinking {
	case ThinkingOn:
		p.ReasoningEffort = "low"
	case ThinkingOff:
		p.ReasoningEffort = "none"
		if len(ollama) != 0 && ollama[0] {
			disabled := false
			p.Think = &disabled
		}
	}
	if stream {
		p.StreamOptions = map[string]bool{"include_usage": true}
	}
	if req.System != "" {
		p.Messages = append(p.Messages, oaMessage{Role: "system", Content: req.System})
	}
	for _, turn := range req.History {
		p.Messages = append(p.Messages, oaMessage{Role: "user", Content: turn.User}, oaMessage{Role: "assistant", Content: turn.Assistant})
	}
	appendPrompt := func(prompt Prompt) error {
		var content any = prompt.Text
		if len(prompt.Images) != 0 {
			parts := make([]oaPart, 0, len(prompt.Images)+1)
			for _, img := range prompt.Images {
				if img.Format != "png" && img.Format != "jpeg" {
					return errors.New("the OpenAI-compatible backend accepts PNG and JPEG images only")
				}
				parts = append(parts, oaPart{Type: "image_url", Image: map[string]string{
					"url": "data:image/" + img.Format + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
				}})
			}
			if hasText(prompt.Text) {
				parts = append(parts, oaPart{Type: "text", Text: prompt.Text})
			}
			content = parts
		}
		p.Messages = append(p.Messages, oaMessage{Role: "user", Content: content})
		return nil
	}
	if err := appendPrompt(Prompt{Text: req.Text, Images: req.Images}); err != nil {
		return oaPayload{}, err
	}
	for _, prompt := range req.InitialSteering {
		if err := appendPrompt(prompt); err != nil {
			return oaPayload{}, err
		}
	}

	for _, turn := range req.ToolTurns {
		calls := make([]oaToolCall, 0, len(turn.Calls))
		for _, call := range turn.Calls {
			calls = append(calls, oaToolCall{ID: call.ID, Type: "function", Function: oaFunction{Name: call.Name, Arguments: call.Arguments}})
		}
		p.Messages = append(p.Messages, oaMessage{Role: "assistant", Content: turn.Text, ToolCalls: calls})
		var toolImages []Image
		for _, call := range turn.Calls {
			p.Messages = append(p.Messages, oaMessage{Role: "tool", ToolCallID: call.ID, Content: turn.Results[call.ID]})
			toolImages = append(toolImages, turn.ResultImages[call.ID]...)
		}
		if len(toolImages) > 0 {
			parts := make([]oaPart, 0, len(toolImages)+1)
			for _, img := range toolImages {
				if img.Format != "png" && img.Format != "jpeg" {
					return oaPayload{}, errors.New("the OpenAI-compatible backend accepts PNG and JPEG images only")
				}
				parts = append(parts, oaPart{Type: "image_url", Image: map[string]string{
					"url": "data:image/" + img.Format + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
				}})
			}
			parts = append(parts, oaPart{Type: "text", Text: "Image(s) returned by the read tool."})
			p.Messages = append(p.Messages, oaMessage{Role: "user", Content: parts})
		}
		for _, prompt := range turn.Following {
			if err := appendPrompt(prompt); err != nil {
				return oaPayload{}, err
			}
		}
	}
	for _, tool := range req.Tools {
		p.Tools = append(p.Tools, map[string]any{"type": "function", "function": map[string]any{
			"name": tool.Name, "description": tool.Description, "parameters": tool.Parameters,
		}})
	}
	if len(p.Tools) > 0 {
		if req.ToolChoice != "" && req.ToolChoice != "auto" && req.ToolChoice != "required" && req.ToolChoice != "none" {
			return oaPayload{}, errors.New("invalid tool choice")
		}
		p.ToolChoice = req.ToolChoice
	}
	return p, nil
}

func (b *OpenAI) SupportsTools() bool { return b != nil }

func (b *OpenAI) Send(ctx context.Context, req Request, onText func(string)) Result {
	if b != nil && b.anthropic {
		req.Provider, req.API = "anthropic", "anthropic-messages"
		var reply reply
		if err := ctx.Err(); err != nil {
			return reply.result(ctx, "error", err)
		}
		if err := validateSend(req); err != nil {
			return reply.result(ctx, "error", err)
		}
		if req.Thinking == ThinkingOn {
			return reply.result(ctx, "error", errors.New("explicit Anthropic thinking is not supported; use /think auto or /think off"))
		}
		if req.MaxOutput == 0 {
			limit, err := b.anthropicOutputLimit(ctx, req.Model)
			if err != nil {
				return reply.result(ctx, "error", err)
			}
			req.MaxOutput = limit
		}
	}
	return runToolLoop(ctx, req, onText, b.sendOnce)
}

func (b *OpenAI) sendOnce(ctx context.Context, req Request, onText func(string)) Result {
	var reply reply
	fail := func(err error) Result { return reply.result(ctx, "error", err) }
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if b.endpoint == nil {
		return fail(errEndpoint)
	}
	if b.anthropic {
		return b.sendAnthropic(ctx, req, onText)
	}
	if err := validateSend(req); err != nil {
		return fail(err)
	}
	req.Model = b.EffectiveModel(req.Model, req.Thinking)
	instruct := isOllamaEndpoint(b.endpoint) && req.Model == qwen4BInstruct
	if instruct && req.Thinking == ThinkingOff {
		req.Thinking = ThinkingAuto // These weights do not have a thinking mode.
	}
	payload, err := openAIPayload(req, b.stream, isOllamaEndpoint(b.endpoint))
	if err != nil {
		return fail(err)
	}
	if _, registered := ProviderForEndpoint(b.endpoint.String()); registered && !b.LocalOllama() && req.Thinking == ThinkingOff {
		payload.ReasoningEffort = ""
	}
	response, err := b.postCompletion(ctx, payload)
	if err != nil {
		return fail(err)
	}
	var rejection openAIRejection
	toolsDisabled := false
	for response.StatusCode == http.StatusBadRequest || response.StatusCode == http.StatusUnprocessableEntity || response.StatusCode == http.StatusRequestEntityTooLarge {
		rejection = readOpenAIRejection(response.Body)
		// Retry only explicitly rejected optional parameters, before any
		// response text or tool calls have been delivered. Each field can be
		// removed once, so providers rejecting both need at most two retries.
		retry := false
		if len(payload.Tools) > 0 && !toolsDisabled && req.ToolFallbackSystem != "" && rejection.rejectsTools() {
			payload.Tools, payload.ToolChoice = nil, ""
			if req.ToolFallbackSystem != "" {
				for i := range payload.Messages {
					if payload.Messages[i].Role == "system" {
						payload.Messages[i].Content = req.ToolFallbackSystem
						break
					}
				}
			}
			toolsDisabled, retry = true, true
		}
		if !retry {
			switch rejection.rejectedParameter() {
			case "reasoning_effort":
				if req.Thinking == ThinkingOff && payload.ReasoningEffort != "" {
					payload.ReasoningEffort = ""
					retry = true
				}
			case "stream_options":
				if payload.StreamOptions != nil {
					payload.StreamOptions = nil
					retry = true
				}
			}
		}
		if !retry {
			break
		}
		response.Body.Close()
		response, err = b.postCompletion(ctx, payload)
		if err != nil {
			return fail(err)
		}
		rejection = openAIRejection{}
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if instruct && response.StatusCode == http.StatusNotFound {
			return fail(fmt.Errorf("model %s is unavailable; run ollama pull %s", req.Model, qwen4BInstruct))
		}
		if response.StatusCode == http.StatusBadRequest || response.StatusCode == http.StatusUnprocessableEntity || response.StatusCode == http.StatusRequestEntityTooLarge {
			return fail(openAIRejectionError(response.StatusCode, rejection, payload.ReasoningEffort != ""))
		}
		return fail(providerHTTPError("OpenAI-compatible", response.StatusCode, readOpenAIRejection(response.Body)))
	}
	if response.ContentLength > maxResponse {
		return fail(errOALimit)
	}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	isSSE := mediaType == "text/event-stream"
	var reason string
	deliver := onText
	var stripper *thinkStripper
	if req.Thinking == ThinkingOff {
		if isSSE && onText != nil {
			// Stream non-reasoning text immediately while suppressing <think>...</think> blocks.
			stripper = newThinkStripper(onText)
			deliver = stripper.Write
		} else {
			deliver = nil
		}
	}
	consume := func(raw []byte) error { return readOpenAIEvent(raw, isSSE, &reply, &reason, deliver) }
	reader := &io.LimitedReader{R: response.Body, N: maxResponse + 1}
	if isSSE {
		err = readOpenAISSE(ctx, reader, consume)
	} else {
		var raw []byte
		raw, err = io.ReadAll(reader)
		switch {
		case reader.N == 0:
			err = errOALimit
		case err != nil:
			err = openAIIoError(err)
		default:
			err = consume(raw)
		}
	}
	if stripper != nil {
		stripper.Flush()
	}
	if req.Thinking == ThinkingOff {
		reply.stripThinking(nil)
	}
	if err != nil {
		return fail(err)
	}
	switch reason {
	case "stop":
		if len(reply.toolOrder) > 0 && len(req.Tools) > 0 && req.hasToolHandler() {
			return reply.result(ctx, "tool_use", nil)
		}
		return reply.result(ctx, "end_turn", nil)
	case "length":
		return reply.result(ctx, "max_tokens", nil)
	case "tool_calls", "function_call":
		if len(reply.toolOrder) > 0 && len(req.Tools) > 0 && req.hasToolHandler() {
			return reply.result(ctx, "tool_use", nil)
		}
		return reply.result(ctx, "tool_use", errToolUse)
	case "content_filter":
		return reply.result(ctx, "content_filtered", errOAFilter)
	default:
		return fail(errOAIncomplete)
	}
}

func (b *OpenAI) postCompletion(ctx context.Context, payload oaPayload) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, errOANetwork
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errEndpoint
	}
	request.GetBody = nil // Disable automatic transport replay.
	request.Header.Set("Content-Type", "application/json")
	accept := "application/json"
	if payload.Stream {
		accept = "text/event-stream, " + accept
	}
	request.Header.Set("Accept", accept)
	if b.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+b.apiKey)
	}
	response, err := b.client.Do(request)
	if err != nil {
		return nil, openAIIoError(err)
	}
	return response, nil
}

// openAIRejection contains untrusted service data used only for local
// classification. Never echo its fields: providers sometimes include prompts,
// filenames, request headers or credentials in their error messages.
type openAIRejection struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Param   string `json:"param"`
	Message string `json:"message"`
	Context int    `json:"context_length"`
}

func readOpenAIRejection(body io.Reader) openAIRejection {
	data, err := io.ReadAll(io.LimitReader(body, 16<<10))
	if err != nil {
		return openAIRejection{}
	}
	var rejection openAIRejection
	var envelope struct {
		Error         json.RawMessage `json:"error"`
		ContextLength int             `json:"context_length"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return openAIRejection{}
	}
	rejection.Context = envelope.ContextLength
	if json.Unmarshal(envelope.Error, &rejection) == nil {
		return rejection
	}
	// Some local compatible services use {"error":"..."}.
	var message string
	if json.Unmarshal(envelope.Error, &message) == nil {
		rejection.Message = message
	}
	return rejection
}

func (r openAIRejection) contextLimited() bool {
	text := strings.ToLower(r.Code + " " + r.Type + " " + r.Message)
	for _, marker := range []string{"context_length_exceeded", "context_window_exceeded", "maximum context length", "context length exceeded", "input length exceeds the context length", "input is too long", "prompt is too long", "too many tokens", "context limit exceeded"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func (r openAIRejection) rejectedParameter() string {
	switch r.Code {
	case "unsupported_parameter", "unknown_parameter", "unsupported_value":
		return r.Param
	default:
		return ""
	}
}

func (r openAIRejection) rejectsTools() bool {
	if param := strings.ToLower(r.Param); param == "tools" || param == "tool_choice" || param == "functions" || param == "function_call" {
		return true
	}
	text := strings.ToLower(r.Code + " " + r.Type + " " + r.Message)
	for _, marker := range []string{"tool use is not supported", "tool calls are not supported", "tool calling is not supported", "tool calling is unsupported", "tool_choice is not supported", "tools are not supported", "does not support tools", "does not support tool", "doesn't support tool", "does not support tool calls", "tool support is disabled", "tool capability is not supported", "tool calling is not available", "unsupported tools", "functions are not supported", "does not support function calling", "function calling is not supported"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func openAIRejectionError(status int, rejection openAIRejection, hasReasoning bool) error {
	prefix := fmt.Sprintf("OpenAI-compatible request failed (HTTP %d)", status)
	message := strings.ToLower(rejection.Message)
	code := strings.ToLower(rejection.Code)
	typ := strings.ToLower(rejection.Type)
	if status == http.StatusRequestEntityTooLarge || code == "request_too_large" || code == "payload_too_large" || typ == "request_too_large" {
		return errors.New(prefix + "; the service rejected the request size. Try a smaller file or split it into parts")
	}
	if rejection.contextLimited() || code == "context_length_exceeded" || code == "context_window_exceeded" || typ == "context_length_exceeded" ||
		strings.Contains(message, "maximum context length") || strings.Contains(message, "context window") && (strings.Contains(message, "exceed") || strings.Contains(message, "too long")) ||
		strings.Contains(message, "context length") && (strings.Contains(message, "exceed") || strings.Contains(message, "too long")) {
		hint := prefix + "; the model's context limit was exceeded. Try a smaller file, start a new session, or clear old context"
		if rejection.Context > 0 {
			hint += fmt.Sprintf(" (service limit: %d tokens)", rejection.Context)
		}
		return errors.New(hint)
	}
	if param := rejection.rejectedParameter(); param != "" {
		switch param {
		case "reasoning_effort", "think":
			return errors.New(prefix + "; the service rejected a thinking parameter. Try /think auto")
		case "stream_options":
			return errors.New(prefix + "; the service rejected streaming options")
		case "tools", "tool_choice":
			return errors.New(prefix + "; the service rejected tool calling. Try /style chat-only or --no-tools")
		}
	}
	if rejection.rejectsTools() {
		return errors.New(prefix + "; this endpoint/model does not support tool calling")
	}
	if hasReasoning {
		return errors.New(prefix + "; check thinking support or use /think auto")
	}
	return errors.New(prefix + "; check the model's context, image and tool support")
}

func openAIIoError(err error) error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return fmt.Errorf("%w; for a slow model response, increase --response-timeout", errOATimeout)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errOAIncomplete
	}
	return errOANetwork
}

func readOpenAISSE(ctx context.Context, reader *io.LimitedReader, consume func([]byte) error) error {
	input := bufio.NewReader(reader)
	var event []byte
	first := true
	var remaining int64 = maxResponse
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := input.ReadString('\n')
		remaining -= int64(len(line))
		if remaining < 0 {
			return errOALimit
		}
		if err != nil {
			return openAIIoError(err)
		}
		if first {
			line = strings.TrimPrefix(line, "\xef\xbb\xbf")
			first = false
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if len(event) == 0 {
				continue
			}
			data := bytes.TrimSuffix(event, []byte{'\n'})
			if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
				return nil
			}
			if err := consume(data); err != nil {
				return err
			}
			event = event[:0]
			continue
		}
		if field, value, _ := strings.Cut(line, ":"); field == "data" {
			event = append(event, strings.TrimPrefix(value, " ")...)
			event = append(event, '\n')
			// Some OpenAI-compatible servers flush one complete JSON data line
			// per token but omit the blank line required by the SSE spec. Deliver
			// complete JSON immediately; keep accumulating genuinely multiline
			// data fields until their normal blank-line delimiter.
			data := bytes.TrimSuffix(event, []byte{'\n'})
			if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
				return nil
			}
			if json.Valid(data) {
				if err := consume(data); err != nil {
					return err
				}
				event = event[:0]
			}
		}
	}
}

func readOpenAIEvent(raw []byte, isSSE bool, reply *reply, reason *string, onText func(string)) error {
	var event map[string]json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &event) != nil || event == nil || event["error"] != nil {
		return errOAReply
	}
	if rawUsage := event["usage"]; rawUsage != nil {
		var u struct {
			Input   *int `json:"prompt_tokens"`
			Output  *int `json:"completion_tokens"`
			Total   *int `json:"total_tokens"`
			Cached  *int `json:"cached_tokens"`
			Hit     *int `json:"prompt_cache_hit_tokens"`
			Details *struct {
				Cached  *int `json:"cached_tokens"`
				Write   *int `json:"cache_write_tokens"`
				Write1h *int `json:"cache_write_1h_tokens"`
			} `json:"prompt_tokens_details"`
		}
		if json.Unmarshal(rawUsage, &u) == nil {
			if usage := readUsage(u.Input, u.Output, u.Total); usage != nil {
				switch {
				case u.Details != nil && u.Details.Cached != nil:
					usage.CacheReadTokens = max(0, *u.Details.Cached)
				case u.Hit != nil:
					usage.CacheReadTokens = max(0, *u.Hit)
				case u.Cached != nil:
					usage.CacheReadTokens = max(0, *u.Cached)
				}
				if u.Details != nil && u.Details.Write != nil {
					usage.CacheWriteTokens = max(0, *u.Details.Write)
				}
				if u.Details != nil && u.Details.Write1h != nil {
					usage.CacheWrite1hTokens = max(0, *u.Details.Write1h)
				}
				usage.CacheWrite1hTokens = min(usage.CacheWriteTokens, usage.CacheWrite1hTokens)
				usage.PromptIncludesCache = usage.CacheReadTokens > 0 || usage.CacheWriteTokens > 0
				reply.usage = usage
			}
		}
	}
	if event["choices"] == nil {
		return nil
	}
	var choices []json.RawMessage
	if json.Unmarshal(event["choices"], &choices) != nil || choices == nil {
		return errOAReply
	}
	if len(choices) == 0 {
		return nil
	}
	var choice map[string]json.RawMessage
	if json.Unmarshal(choices[0], &choice) != nil || choice == nil {
		return errOAReply
	}
	key := "message"
	if isSSE {
		key = "delta"
	}
	if rawContent := choice[key]; rawContent != nil || !isSSE {
		var content map[string]json.RawMessage
		if json.Unmarshal(rawContent, &content) != nil || content == nil {
			return errOAReply
		}
		var text string
		if json.Unmarshal(content["content"], &text) == nil {
			reply.append(text, onText)
		}
		if rawCalls := content["tool_calls"]; rawCalls != nil {
			var calls []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			}
			if json.Unmarshal(rawCalls, &calls) != nil {
				return errOAReply
			}
			for i, call := range calls {
				index := i
				if call.Index != nil {
					index = *call.Index
				}
				if index < 0 || index > 32 {
					return errOAReply
				}
				reply.appendToolCall(index, call.ID, call.Function.Name, call.Function.Arguments)
			}
		}
	}
	if rawReason := choice["finish_reason"]; rawReason != nil && !bytes.Equal(rawReason, []byte("null")) {
		*reason = ""
		_ = json.Unmarshal(rawReason, reason)
	}
	return nil
}
