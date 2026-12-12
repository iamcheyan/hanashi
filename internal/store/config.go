// Package store manages local settings and conversations with fallback to the legacy layout.
package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/theme"
)

// Options holds command-line overrides. MaxOutputSet distinguishes an explicit zero from an omitted option.
type Options struct {
	ConfigPath, Provider, Endpoint, Region, Profile, Model, Language, Style, Harness, Theme string
	MaxInput, MaxOutput                                                                     int
	NoHistory, NoSaveImages, NoTools, NoReadOutside, MaxOutputSet                           bool
	Thinking, ResponseTimeout                                                               string
	SaveImages, Stream, Tools, Fullscreen                                                   *bool
}

type Settings struct {
	SteeringMode, FollowUpMode                                                                                     string
	Provider, Endpoint, Region, Profile, Model, Language, Style, Harness, Theme, System, StateDir, ConversationDir string
	MaxInput, MaxOutput, MaxEdge, MaxBytes                                                                         int
	Stream, History, SaveImages, Tools, ReadOutside                                                                bool
	VimMode, Fullscreen                                                                                            bool
	WebEnabled, WebPiSessions                                                                                      bool
	WebAddr                                                                                                        string
	ProviderConfigured                                                                                             bool
	PiProvider                                                                                                     string
	NPUModelDir, NPUPython                                                                                         string
	Models                                                                                                         map[string]ModelInfo
	PiDefaultTools                                                                                                 []string
	PiDefaultToolsSet, PiModelConfigured                                                                           bool
	PiSessionDir                                                                                                   *string
	PiRun                                                                                                          PiRunSettings
	Thinking                                                                                                       chat.Thinking
	ResponseTimeout                                                                                                time.Duration
	Index                                                                                                          IndexSettings
	Search                                                                                                         SearchSettings
}

// SearchSettings configures optional web search. It is used only while
// token-saver mode is off and never stores credentials.
type SearchSettings struct {
	Enabled                       bool
	Provider, Endpoint, APIKeyEnv string
	MaxResults                    int
	Timeout                       time.Duration
}

// IndexSettings configures workspace retrieval. An empty Endpoint and Model
// select the managed local XERJ backend.
type IndexSettings struct {
	Enabled                                bool
	Endpoint, Model, APIKeyEnv             string
	TopK, MaxChars, MaxFiles, MaxFileBytes int
}

type ModelInfo struct {
	ContextWindow                                                     int
	CacheReadPerMillion, CacheWritePerMillion, CacheWrite1hPerMillion *float64
	ID                                                                string
	Vision                                                            *bool
	InputPerMillion, OutputPerMillion                                 *float64
}

var (
	modelRE     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.:_/-]*$`)
	aliasRE     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	regionRE    = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)
	authorityRE = regexp.MustCompile(`^(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9.-]+)(:[0-9]+)?$`)
	envNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func validModel(id string) bool {
	return len(id) <= 2048 && modelRE.MatchString(id) && !strings.Contains(id, ":prompt/") && !strings.Contains(id, ":prompt-version/")
}

func validLanguage(code string) bool { return code == "zh" || code == "en" || code == "ja" }

const StyleChatOnly = "chat-only"

const (
	HarnessChat     = "chat"
	HarnessReadOnly = "readonly"
	HarnessFull     = "full"
)

func ValidHarness(mode string) bool {
	return mode == HarnessChat || mode == HarnessReadOnly || mode == HarnessFull
}

func ValidStyle(mode string) bool {
	return mode == "normal" || mode == "brief" || mode == "detailed" || mode == StyleChatOnly
}

func validSearchProvider(provider string) bool {
	return provider == "brave" || provider == "tavily" || provider == "searxng"
}

func (s Settings) ResolveModel(choice string) (string, error) {
	if m, ok := s.Models[choice]; ok {
		return m.ID, nil
	}
	if !validModel(choice) {
		return "", errors.New("invalid model ID or ARN (Prompt Management ARNs are not supported)")
	}
	return choice, nil
}

func (s Settings) ModelInfo(id string) ModelInfo {
	for _, m := range s.Models {
		if m.ID == id {
			return m
		}
	}
	return ModelInfo{ID: id}
}

func canonicalEndpoint(value string) (string, error) {
	return canonicalServiceURL(value, "/chat/completions", "endpoint must be a full /chat/completions URL without credentials, query, or fragment; HTTP is allowed only on loopback")
}

func canonicalEmbeddingEndpoint(value string) (string, error) {
	return canonicalServiceURL(value, "/embeddings", "index.endpoint must be a full /embeddings URL without credentials, query, or fragment; HTTP is allowed only on loopback")
}

func canonicalSearchEndpoint(value string) (string, error) {
	return canonicalServiceURL(value, "", "search.endpoint must be a full URL without credentials, query, or fragment; HTTP is allowed only on loopback")
}

func canonicalServiceURL(value, suffix, message string) (string, error) {
	bad := errors.New(message)
	for _, c := range value {
		if c < '!' || c > '~' || strings.ContainsRune(`\?#`, c) {
			return "", bad
		}
	}
	u, err := url.Parse(value)
	if err != nil || u.User != nil || !authorityRE.MatchString(u.Host) {
		return "", bad
	}
	// Preserve the raw path (including escape spelling), as Python does when hashing the namespace.
	_, rest, ok := strings.Cut(value, "://")
	i := strings.IndexByte(rest, '/')
	if !ok || i < 0 || !strings.HasSuffix(rest[i:], suffix) {
		return "", bad
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")) {
		return "", bad
	}
	authority := host
	if strings.HasPrefix(u.Host, "[") {
		// URL parsing alone accepts invalid bracketed addresses.
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() {
			return "", bad
		}
		authority = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(strings.TrimLeft(p, "0"), 10, 16)
		if err != nil || port == 0 {
			return "", bad
		}
		if !(u.Scheme == "https" && port == 443 || u.Scheme == "http" && port == 80) {
			authority += ":" + strconv.FormatUint(port, 10)
		}
	}
	return u.Scheme + "://" + authority + rest[i:], nil
}

func xdgDir(key, fallback string) (string, error) {
	base := os.Getenv(key)
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", errors.New("cannot determine home directory")
		}
		base = filepath.Join(home, fallback)
	}
	current := filepath.Join(base, "hoshi")
	legacy := filepath.Join(base, "hanashi")
	return preferExisting(current, legacy), nil
}

// preferExisting keeps an existing legacy location in use without moving data.
func preferExisting(current, legacy string) string {
	if _, err := os.Lstat(current); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(legacy); !errors.Is(err, os.ErrNotExist) {
			return legacy
		}
	}
	return current
}

func readConfig(path string) (map[string]any, error) {
	// Config paths are trusted user inputs and may be dotfile symlinks. Refuse to
	// read pipes or devices (and never echo TOML parser errors, which include values).
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("configuration is not a regular file")
	}
	var raw map[string]any
	_, err = toml.NewDecoder(f).Decode(&raw)
	return raw, err
}

// Load reads Pi-format settings first and falls back to Hoshi's legacy TOML.
func Load(o Options) (Settings, error) {
	var empty Settings
	cwd, err := os.Getwd()
	if err != nil {
		return empty, errors.New("cannot determine current directory")
	}
	configPath := o.ConfigPath
	if strings.HasPrefix(configPath, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return empty, err
		}
		configPath = filepath.Join(home, configPath[2:])
	}
	piPaths := []string{piUserSettingsPath()}
	legacyPath := ""
	if configPath == "" {
		dir, err := xdgDir("XDG_CONFIG_HOME", ".config")
		if err != nil {
			return empty, err
		}
		piPaths = append(piPaths, filepath.Join(dir, "settings.json"))
		legacyPath = preferExisting(filepath.Join(dir, "config.toml"), filepath.Join(filepath.Dir(dir), "hanashi", "config.toml"))
	} else if strings.EqualFold(filepath.Ext(configPath), ".json") {
		piPaths = append(piPaths, configPath)
		if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
			return empty, errors.New("specified configuration file was not found")
		}
	} else {
		legacyPath = configPath
	}
	global, project, err := piSettingsLayers(cwd, piPaths...)
	if err != nil {
		return empty, err
	}
	shared, err := parsePiSettings(global, project)
	if err != nil {
		return empty, err
	}
	raw := make(map[string]any)
	if legacyPath != "" {
		config, err := readConfig(legacyPath)
		if errors.Is(err, os.ErrNotExist) && o.ConfigPath != "" {
			return empty, errors.New("specified configuration file was not found")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return empty, errors.New("cannot read configuration file; check permissions and TOML syntax")
		}
		if config != nil {
			raw = config
		}
	}
	var legacyOverride map[string]any
	if configPath != "" && legacyPath != "" {
		legacyOverride = cloneConfigMap(raw)
	}
	if err := applyPiSettings(raw, shared, o); err != nil {
		return empty, err
	}
	mergeSettingsOverride(raw, legacyOverride)
	mergeHoshiJSON(raw, shared.Hoshi)
	probe := o
	if o.Provider == "" {
		probe.Endpoint, probe.ResponseTimeout = "", ""
	}
	baseline, err := parseConfig(raw, probe)
	if err != nil {
		return empty, err
	}
	if baseline.History {
		prefs, err := (Store{Root: baseline.StateDir, Enabled: true}).RuntimePreferences()
		if err != nil {
			return empty, err
		}
		applyRuntimePreferences(raw, prefs)
	}
	configured, err := parseConfig(raw, o)
	configured.PiDefaultTools = append([]string(nil), shared.DefaultTools...)
	configured.PiDefaultToolsSet = shared.DefaultToolsSet
	configured.PiModelConfigured = shared.DefaultModel != "" && (o.Provider == "" || strings.EqualFold(o.Provider, shared.DefaultProvider))
	configured.PiProvider = shared.DefaultProvider
	if o.Provider != "" {
		configured.PiProvider = o.Provider
	}
	configured.PiSessionDir = shared.SessionDir
	configured.PiRun = shared.PiRunSettings
	return configured, err
}

func cloneConfigMap(source map[string]any) map[string]any {
	copy := make(map[string]any, len(source))
	for key, value := range source {
		if nested, ok := value.(map[string]any); ok {
			copy[key] = cloneConfigMap(nested)
		} else {
			copy[key] = value
		}
	}
	return copy
}

func mergeSettingsOverride(destination, overrides map[string]any) {
	for key, value := range overrides {
		if nested, ok := value.(map[string]any); ok {
			current, _ := destination[key].(map[string]any)
			if current == nil {
				current = make(map[string]any)
				destination[key] = current
			}
			mergeSettingsOverride(current, nested)
		} else {
			destination[key] = value
		}
	}
}

func applyPiSettings(raw map[string]any, settings piSettings, options Options) error {
	set := func(section, key string, value any) {
		table, _ := raw[section].(map[string]any)
		if table == nil {
			table = make(map[string]any)
			raw[section] = table
		}
		table[key] = value
	}
	provider := strings.TrimSpace(settings.DefaultProvider)
	if provider != "" && options.Provider == "" {
		switch strings.ToLower(provider) {
		case "amazon-bedrock", "bedrock":
			set("chat", "provider", "bedrock")
		case "npu":
			set("chat", "provider", "npu")
		default:
			endpoint, ok := chat.PiProviderEndpoint(provider)
			if !ok {
				return errors.New("defaultProvider in settings.json is unsupported by Hoshi; select a supported provider")
			}
			set("chat", "provider", "openai")
			openai, _ := settings.Hoshi["openai"].(map[string]any)
			if _, hasEndpoint := openai["endpoint"]; !hasEndpoint {
				set("openai", "endpoint", endpoint)
			}
		}
	}
	if settings.DefaultModel != "" && (options.Provider == "" || strings.EqualFold(options.Provider, settings.DefaultProvider)) {
		conversation, _ := raw["chat"].(map[string]any)
		switch prefer(options.Provider, conversation["provider"]) {
		case nil, "bedrock", "amazon-bedrock":
			set("aws", "model_id", settings.DefaultModel)
		case chat.NPUProvider:
		default:
			set("openai", "model_id", settings.DefaultModel)
		}
	}
	model := settings.DefaultModel
	if options.Model != "" {
		model = options.Model
	}
	level := settings.DefaultThinkingLevel
	if override := settings.ModelThinkingLevels[provider+"/"+model]; override != "" {
		level = override
	}
	if level == "off" {
		set("chat", "thinking", "off")
	} else if level != "" {
		if strings.EqualFold(provider, "anthropic") {
			set("chat", "thinking", "auto")
		} else {
			set("chat", "thinking", "on")
		}
	}
	if settings.SteeringMode != "" {
		set("chat", "steering_mode", settings.SteeringMode)
	} else if settings.QueueMode != "" {
		set("chat", "steering_mode", settings.QueueMode)
	}
	if settings.FollowUpMode != "" {
		set("chat", "follow_up_mode", settings.FollowUpMode)
	}
	if _, ok := theme.Lookup(settings.Theme); ok {
		set("ui", "theme", settings.Theme)
	}
	switch settings.TUIMode {
	case "regular", "fullscreen":
		set("ui", "fullscreen", settings.TUIMode == "fullscreen")
	}
	if settings.DefaultToolsSet && len(settings.DefaultTools) == 0 {
		set("chat", "tools", false)
	}
	return nil
}

// configReader keeps the first schema error and uses only known field labels in errors.
type configReader struct{ err error }

func (r *configReader) reject(label, why string) {
	if r.err == nil {
		r.err = fmt.Errorf("%s: %s", label, why)
	}
}

func (r *configReader) table(v any, label string, keys ...string) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		r.reject(label, "expected a table")
		return nil
	}
	if len(keys) != 0 {
		for name := range m {
			allowed := false
			for _, k := range keys {
				if k == name {
					allowed = true
					break
				}
			}
			if !allowed {
				r.reject(label, "unknown field; do not put credentials in the configuration")
				break
			}
		}
	}
	return m
}

func fallback(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

func (r *configReader) text(v any, label string, nonblank bool) string {
	s, ok := v.(string)
	if !ok || strings.ContainsRune(s, 0) || nonblank && strings.TrimSpace(s) == "" {
		r.reject(label, "expected a valid string")
		return ""
	}
	return s
}

func (r *configReader) boolean(v any, label string) bool {
	b, ok := v.(bool)
	if !ok {
		r.reject(label, "expected true or false")
	}
	return b
}

func (r *configReader) integer(v any, low, high int64, label string) int {
	n, ok := v.(int64)
	if !ok || n < low || n > high {
		r.reject(label, fmt.Sprintf("expected an integer between %d and %d", low, high))
		return 0
	}
	return int(n)
}

func (r *configReader) price(v any) *float64 {
	n, ok := v.(float64)
	if !ok {
		i, integer := v.(int64)
		if !integer {
			r.reject("model price", "expected a number")
			return nil
		}
		n = float64(i)
	}
	if !(n >= 0 && n <= 1000000) {
		r.reject("model price", "expected a finite number between 0 and 1000000")
		return nil
	}
	return &n
}

func prefer[T comparable](override T, configured any) any {
	var zero T
	if override != zero {
		return override
	}
	return configured
}

func parseConfig(raw map[string]any, o Options) (Settings, error) {
	var r configReader
	var s Settings
	r.table(raw, "configuration", "aws", "openai", "chat", "history", "images", "index", "search", "models", "ui", "web", "npu", "query1")
	table := func(name string, keys ...string) map[string]any {
		return r.table(fallback(raw, name, map[string]any{}), "["+name+"]", keys...)
	}
	aws := table("aws", "region", "profile", "model_id")
	npu := table("npu", "model_dir", "python")
	openai := table("openai", "endpoint", "model_id", "stream", "response_timeout")
	conversation := table("chat", "provider", "max_input_tokens", "max_output_tokens", "system_prompt", "thinking", "tools", "read_outside", "eco", "style", "harness", "steering_mode", "follow_up_mode")
	index := table("index", "enabled", "endpoint", "model", "api_key_env", "top_k", "max_chars", "max_files", "max_file_bytes")
	search := table("search", "enabled", "provider", "endpoint", "api_key_env", "max_results", "timeout")
	s.Thinking = chat.Thinking(r.text(prefer(o.Thinking, fallback(conversation, "thinking", "off")), "chat.thinking", true))
	if !s.Thinking.Valid() {
		r.reject("chat.thinking", "expected auto, on, or off")
	}
	history := table("history", "enabled", "save_images")
	images := table("images", "max_edge", "max_bytes")
	ui := table("ui", "language", "vim_mode", "theme", "fullscreen")
	web := table("web", "enabled", "address", "pi_sessions")
	s.Models = make(map[string]ModelInfo)
	seen := make(map[string]bool)
	for alias, v := range table("models") {
		if !aliasRE.MatchString(alias) {
			r.reject("model alias", "expected 1–64 letters, digits, dots, underscores, or hyphens")
		}
		m := r.table(v, "model", "id", "vision", "context_window", "input_per_million", "output_per_million", "cache_read_per_million", "cache_write_per_million", "cache_write_1h_per_million")
		info := ModelInfo{ID: r.text(m["id"], "model ID", true)}
		if !validModel(info.ID) {
			r.reject("model ID", "invalid model ID or ARN")
		}
		if seen[info.ID] {
			r.reject("models", "different aliases cannot have the same model ID")
		}
		seen[info.ID] = true
		if v, ok := m["context_window"]; ok {
			info.ContextWindow = r.integer(v, 1, 2147483647, "context_window")
		}
		if v, ok := m["vision"]; ok {
			b := r.boolean(v, "vision")
			info.Vision = &b
		}
		in, out := m["input_per_million"], m["output_per_million"]
		if (in == nil) != (out == nil) {
			r.reject("model price", "input and output prices must be set together")
		}
		if in != nil && out != nil {
			info.InputPerMillion, info.OutputPerMillion = r.price(in), r.price(out)
		}
		for key, dest := range map[string]**float64{"cache_read_per_million": &info.CacheReadPerMillion, "cache_write_per_million": &info.CacheWritePerMillion, "cache_write_1h_per_million": &info.CacheWrite1hPerMillion} {
			if v, ok := m[key]; ok {
				if in == nil || out == nil {
					r.reject("model price", "cache prices require input and output prices")
				}
				*dest = r.price(v)
			}
		}
		s.Models[alias] = info
	}
	s.Language = r.text(fallback(ui, "language", "zh"), "ui.language", true)
	s.VimMode = r.boolean(fallback(ui, "vim_mode", false), "ui.vim_mode")
	s.Fullscreen = r.boolean(fallback(ui, "fullscreen", true), "ui.fullscreen")
	if o.Fullscreen != nil {
		s.Fullscreen = *o.Fullscreen
	}
	s.Theme = strings.ToLower(r.text(prefer(o.Theme, fallback(ui, "theme", theme.Default().Name)), "ui.theme", true))
	if _, ok := theme.Lookup(s.Theme); !ok {
		r.reject("ui.theme", "expected one of: "+strings.Join(theme.Names(), ", "))
	}
	s.WebEnabled = r.boolean(fallback(web, "enabled", false), "web.enabled")
	s.WebAddr = r.text(fallback(web, "address", "127.0.0.1:8765"), "web.address", true)
	s.WebPiSessions = r.boolean(fallback(web, "pi_sessions", false), "web.pi_sessions")
	if !authorityRE.MatchString(s.WebAddr) {
		r.reject("web.address", "expected host:port")
	}
	if !validLanguage(s.Language) || o.Language != "" && !validLanguage(o.Language) {
		r.reject("language", "expected zh, en, or ja")
	}
	if o.Language != "" {
		s.Language = o.Language
	}
	s.Provider = r.text(prefer(o.Provider, fallback(conversation, "provider", "bedrock")), "chat.provider", true)
	s.ProviderConfigured = o.Provider != "" || conversation["provider"] != nil
	if s.Provider != "bedrock" && s.Provider != "openai" && s.Provider != chat.NPUProvider {
		r.reject("provider", "expected bedrock, openai, or npu")
	}
	if o.Endpoint != "" && s.Provider != "openai" {
		r.reject("--endpoint", "requires provider openai")
	}
	endpoint := r.text(prefer(o.Endpoint, fallback(openai, "endpoint", "http://localhost:11434/v1/chat/completions")), "openai.endpoint", true)
	var err error
	s.Endpoint, err = canonicalEndpoint(endpoint)
	if err != nil {
		r.reject("openai.endpoint", err.Error())
	}
	s.Stream = r.boolean(fallback(openai, "stream", true), "openai.stream")
	if o.Stream != nil {
		s.Stream = *o.Stream
	}
	if o.ResponseTimeout != "" && (s.Provider == "bedrock" || s.Provider == chat.NPUProvider) {
		r.reject("--response-timeout", "requires an OpenAI-compatible provider")
	}
	timeout := r.text(prefer(o.ResponseTimeout, fallback(openai, "response_timeout", chat.DefaultOpenAIReadTimeout.String())), "openai.response_timeout", true)
	s.ResponseTimeout, err = time.ParseDuration(timeout)
	if err != nil || s.ResponseTimeout < time.Second || s.ResponseTimeout > time.Hour {
		r.reject("openai.response_timeout", "expected a duration from 1s to 1h, for example 5m")
	}
	backend := aws
	if s.Provider == "openai" {
		backend = openai
	}
	if s.Provider == chat.NPUProvider {
		s.NPUModelDir = r.text(fallback(npu, "model_dir", ""), "npu.model_dir", true)
		s.NPUPython = r.text(fallback(npu, "python", "python"), "npu.python", true)
		if s.NPUModelDir != "" {
			s.NPUModelDir, err = filepath.Abs(s.NPUModelDir)
			if err != nil {
				r.reject("npu.model_dir", "expected a valid directory path")
			}
		}
		s.Model = chat.NPUModel
		if o.Model != "" && o.Model != s.Model {
			r.reject("--model", "configure npu.model_dir to choose the Intel NPU model")
		}
	} else if v := prefer(o.Model, backend["model_id"]); v != nil {
		s.Model, err = s.ResolveModel(r.text(v, "model_id", true))
		if err != nil {
			r.reject("model_id", err.Error())
		}
	}
	if v := prefer(o.Region, aws["region"]); v != nil {
		s.Region = r.text(v, "aws.region", true)
		if !regionRE.MatchString(s.Region) {
			r.reject("aws.region", "invalid region")
		}
	}
	if v := prefer(o.Profile, aws["profile"]); v != nil {
		s.Profile = r.text(v, "aws.profile", true)
	}
	s.MaxInput = r.integer(prefer(int64(o.MaxInput), fallback(conversation, "max_input_tokens", int64(4000000))), 64, 4000000, "max_input_tokens")
	configuredOutput := fallback(conversation, "max_output_tokens", int64(0))
	if o.MaxOutputSet || o.MaxOutput != 0 {
		configuredOutput = int64(o.MaxOutput)
	} else if old, ok := configuredOutput.(int64); ok && old == 256000 {
		// Older releases wrote 256000 as the default ceiling.
		configuredOutput = int64(0)
	}
	s.MaxOutput = r.integer(configuredOutput, 0, 2147483647, "max_output_tokens")
	s.System = r.text(fallback(conversation, "system_prompt", ""), "system_prompt", false)
	s.SteeringMode = r.text(fallback(conversation, "steering_mode", "one-at-a-time"), "chat.steering_mode", true)
	s.FollowUpMode = r.text(fallback(conversation, "follow_up_mode", "one-at-a-time"), "chat.follow_up_mode", true)
	for _, mode := range []string{s.SteeringMode, s.FollowUpMode} {
		if mode != "all" && mode != "one-at-a-time" {
			r.reject("chat queue mode", "expected all or one-at-a-time")
		}
	}
	s.Harness = r.text(prefer(o.Harness, fallback(conversation, "harness", HarnessReadOnly)), "chat.harness", true)
	if !ValidHarness(s.Harness) {
		r.reject("chat.harness", "expected chat, readonly, or full")
	}
	s.Tools = r.boolean(fallback(conversation, "tools", true), "chat.tools")
	if o.Tools != nil {
		s.Tools = *o.Tools
	}
	if o.NoTools {
		s.Tools = false
	}
	s.ReadOutside = r.boolean(fallback(conversation, "read_outside", true), "chat.read_outside")
	if o.NoReadOutside {
		s.ReadOutside = false
	}
	s.Style = r.text(prefer(o.Style, fallback(conversation, "style", "normal")), "chat.style", true)
	if !ValidStyle(s.Style) {
		r.reject("chat.style", "expected brief, normal, detailed, or chat-only")
	}
	s.MaxEdge = r.integer(fallback(images, "max_edge", int64(2000)), 64, 8000, "images.max_edge")
	s.MaxBytes = r.integer(fallback(images, "max_bytes", int64(3538943)), 1024, 3750000, "images.max_bytes")
	if rawEndpoint := r.text(fallback(index, "endpoint", ""), "index.endpoint", false); rawEndpoint != "" {
		s.Index.Endpoint, err = canonicalEmbeddingEndpoint(rawEndpoint)
		if err != nil {
			r.reject("index.endpoint", err.Error())
		}
	}
	s.Index.Model = r.text(fallback(index, "model", ""), "index.model", false)
	if s.Index.Model != "" && !validModel(s.Index.Model) {
		r.reject("index.model", "invalid embedding model name")
	}
	// Configuring both endpoint and model enables the index unless disabled
	// explicitly. Enabling with neither selects the managed local backend.
	_, enabledSet := index["enabled"]
	enabledByDefault := !enabledSet && s.Index.Endpoint != "" && s.Index.Model != ""
	s.Index.Enabled = r.boolean(fallback(index, "enabled", enabledByDefault), "index.enabled")
	if s.Index.Model != "" && s.Index.Endpoint == "" {
		r.reject("index.endpoint", "required with a custom embedding backend")
	}
	if s.Index.Endpoint != "" && s.Index.Model == "" {
		r.reject("index.model", "required with a custom embedding backend")
	}
	s.Index.APIKeyEnv = r.text(fallback(index, "api_key_env", ""), "index.api_key_env", false)
	if s.Index.APIKeyEnv != "" && !envNameRE.MatchString(s.Index.APIKeyEnv) {
		r.reject("index.api_key_env", "expected an environment variable name")
	}
	s.Index.TopK = r.integer(fallback(index, "top_k", int64(6)), 1, 20, "index.top_k")
	s.Index.MaxChars = r.integer(fallback(index, "max_chars", int64(6000)), 1000, 40000, "index.max_chars")
	s.Index.MaxFiles = r.integer(fallback(index, "max_files", int64(2000)), 1, 20000, "index.max_files")
	s.Index.MaxFileBytes = r.integer(fallback(index, "max_file_bytes", int64(262144)), 1024, 16777216, "index.max_file_bytes")
	s.Search.Provider = strings.ToLower(strings.TrimSpace(r.text(fallback(search, "provider", ""), "search.provider", false)))
	if s.Search.Provider == "" {
		if os.Getenv("TAVILY_API_KEY") != "" {
			s.Search.Provider = "tavily"
		} else if os.Getenv("BRAVE_API_KEY") != "" {
			s.Search.Provider = "brave"
		}
	}
	rawSearchEndpoint := r.text(fallback(search, "endpoint", ""), "search.endpoint", false)
	searchEndpointSet := rawSearchEndpoint != ""
	if searchEndpointSet {
		s.Search.Endpoint, err = canonicalSearchEndpoint(rawSearchEndpoint)
		if err != nil {
			r.reject("search.endpoint", err.Error())
		}
	}
	if s.Search.Provider == "" && searchEndpointSet {
		s.Search.Provider = "searxng"
	}
	if s.Search.Provider != "" && !validSearchProvider(s.Search.Provider) {
		r.reject("search.provider", "expected brave, tavily, or searxng")
	}
	_, searchEnabledSet := search["enabled"]
	searchEnabledByDefault := !searchEnabledSet && (s.Search.Provider != "" || searchEndpointSet)
	s.Search.Enabled = r.boolean(fallback(search, "enabled", searchEnabledByDefault), "search.enabled")
	if s.Search.Enabled && s.Search.Provider == "" {
		r.reject("search.provider", "required when search is enabled")
	}
	switch s.Search.Provider {
	case "brave":
		if !searchEndpointSet {
			s.Search.Endpoint = "https://api.search.brave.com/res/v1/web/search"
		}
		if s.Search.APIKeyEnv == "" {
			s.Search.APIKeyEnv = "BRAVE_API_KEY"
		}
	case "tavily":
		if !searchEndpointSet {
			s.Search.Endpoint = "https://api.tavily.com/search"
		}
		if s.Search.APIKeyEnv == "" {
			s.Search.APIKeyEnv = "TAVILY_API_KEY"
		}
	case "searxng":
		if s.Search.Enabled && !searchEndpointSet {
			r.reject("search.endpoint", "required for searxng")
		}
	}
	if s.Search.Endpoint != "" {
		s.Search.Endpoint, err = canonicalSearchEndpoint(s.Search.Endpoint)
		if err != nil {
			r.reject("search.endpoint", err.Error())
		}
	}
	s.Search.APIKeyEnv = r.text(fallback(search, "api_key_env", s.Search.APIKeyEnv), "search.api_key_env", false)
	if s.Search.APIKeyEnv != "" && !envNameRE.MatchString(s.Search.APIKeyEnv) {
		r.reject("search.api_key_env", "expected an environment variable name")
	}
	s.Search.MaxResults = r.integer(fallback(search, "max_results", int64(5)), 1, 20, "search.max_results")
	searchTimeout := r.text(fallback(search, "timeout", "20s"), "search.timeout", true)
	s.Search.Timeout, err = time.ParseDuration(searchTimeout)
	if err != nil || s.Search.Timeout < 5*time.Second || s.Search.Timeout > 2*time.Minute {
		r.reject("search.timeout", "expected a duration from 5s to 2m")
	}
	s.History = r.boolean(fallback(history, "enabled", true), "history.enabled") && !o.NoHistory
	s.SaveImages = r.boolean(fallback(history, "save_images", false), "history.save_images")
	if o.SaveImages != nil {
		s.SaveImages = *o.SaveImages
	}
	s.SaveImages = s.SaveImages && s.History && !o.NoSaveImages
	if r.err != nil {
		return Settings{}, r.err
	}
	s.StateDir, err = xdgDir("XDG_STATE_HOME", ".local/state")
	if err != nil {
		return Settings{}, err
	}
	s.setConversationDir()
	return s, nil
}

// WithOpenAIEndpoint preserves current chat settings while switching providers.
func (s Settings) WithOpenAIEndpoint(endpoint string) (Settings, error) {
	canonical, err := canonicalEndpoint(endpoint)
	if err != nil {
		return Settings{}, err
	}
	s.Provider, s.Endpoint = "openai", canonical
	s.setConversationDir()
	return s, nil
}

func (s *Settings) setConversationDir() {
	s.ConversationDir = s.StateDir
	if s.Provider == chat.NPUProvider {
		scope := sha256.Sum256([]byte(s.NPUModelDir))
		s.ConversationDir = fmt.Sprintf("%s-npu-%x", s.StateDir, scope[:12])
	}
	if s.Provider == "openai" {
		scope := sha256.Sum256([]byte(s.Endpoint))
		suffix := fmt.Sprintf("-openai-%x", scope[:12])
		s.ConversationDir = preferExisting(s.StateDir+suffix, filepath.Join(filepath.Dir(s.StateDir), "hanashi"+suffix))
	}
}
