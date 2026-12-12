package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadPiSettingsJSONAndHoshiExtension(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := "{\"defaultProvider\":\"anthropic\",\"defaultModel\":\"claude-sonnet-4-6\",\"defaultThinkingLevel\":\"high\",\"steeringMode\":\"all\",\"followUpMode\":\"one-at-a-time\",\"compaction\":{\"reserveTokens\":4096},\"extraPiSetting\":true,\"hoshi\":{\"chat\":{\"maxInputTokens\":8192,\"harness\":\"readonly\"},\"ui\":{\"language\":\"en\"}}}"
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "openai" || got.PiProvider != "anthropic" || got.Model != "claude-sonnet-4-6" || got.Endpoint != "https://api.anthropic.com/v1/chat/completions" {
		t.Fatalf("Pi provider/model settings = %q (%q)/%q %q", got.Provider, got.PiProvider, got.Model, got.Endpoint)
	}
	if got.Thinking != "auto" || got.SteeringMode != "all" || got.FollowUpMode != "one-at-a-time" {
		t.Fatalf("Pi interaction settings = thinking %q, queues %q/%q", got.Thinking, got.SteeringMode, got.FollowUpMode)
	}
	if got.MaxInput != 8192 || got.Language != "en" || got.PiRun.Compaction.ReserveTokens == nil || *got.PiRun.Compaction.ReserveTokens != 4096 {
		t.Fatalf("Hoshi namespace or Pi run settings not loaded: %+v", got)
	}
	if got.PiDefaultToolsSet || len(got.PiDefaultTools) != 0 {
		t.Fatalf("Pi default tools = %#v, set=%v", got.PiDefaultTools, got.PiDefaultToolsSet)
	}
	if got.Harness != HarnessReadOnly {
		t.Fatalf("Pi defaultTools must not upgrade Hoshi's default harness: %q", got.Harness)
	}
}

func TestPiSettingsAcceptToolNamesProvidedByPiExtensions(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := `{"defaultTools":["read","bash","my-extension-tool"]}`
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(Options{})
	if err != nil {
		t.Fatalf("Pi extension tool name should not make a shared settings file unloadable: %v", err)
	}
	if got.Harness != HarnessReadOnly || strings.Join(got.PiDefaultTools, ",") != "read,bash,my-extension-tool" {
		t.Fatalf("extension tool selection was not preserved: %#v", got.PiDefaultTools)
	}
}

func TestCopiedPiSettingsRetainLegacyHoshiAccessPolicy(t *testing.T) {
	agentDir := t.TempDir()
	configDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("XDG_CONFIG_HOME", configDir)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	hoshiDir := filepath.Join(configDir, "hoshi")
	if err := os.Mkdir(hoshiDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hoshiDir, "config.toml"), []byte("[chat]\nread_outside = false\ntools = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	settings := []byte("\uFEFF{\"defaultModel\":\"project-model\",\"defaultTools\":[\"read\",\"bash\",\"edit\",\"write\"]}")
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Harness != HarnessReadOnly || got.ReadOutside || got.Tools || got.Model != "project-model" {
		t.Fatalf("shared settings changed Hoshi's access policy: harness=%s readOutside=%v tools=%v model=%s", got.Harness, got.ReadOutside, got.Tools, got.Model)
	}
}

func TestPiSettingsProjectOverridesUserAndCLI(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte("{\"defaultProvider\":\"openai\",\"defaultModel\":\"gpt-4.1-mini\",\"defaultTools\":[\"read\",\"bash\",\"edit\",\"write\"]}"), 0600); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(cwd, ".pi")
	if err := os.Mkdir(projectDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "settings.json"), []byte("{\"defaultModel\":\"project-model\",\"defaultTools\":[\"-bash\",\"+grep\"]}"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(Options{Model: "cli-model"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "cli-model" || strings.Join(got.PiDefaultTools, ",") != "read,edit,write,grep" {
		t.Fatalf("project and CLI precedence = model %q tools %#v", got.Model, got.PiDefaultTools)
	}
}

func TestPiSettingsExampleLoadsAsSharedConfiguration(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings, err := Load(Options{ConfigPath: filepath.Join("..", "..", "settings.example.json")})
	if err != nil {
		t.Fatal(err)
	}
	if settings.PiProvider != "openai" || settings.Model != "gpt-4.1-mini" || settings.Endpoint != "https://api.openai.com/v1/chat/completions" ||
		settings.PiRun.Compaction.ReserveTokens == nil || settings.PiRun.Retry.MaxRetries == nil {
		t.Fatalf("example Pi settings did not load: %+v", settings)
	}
}

func TestProjectHoshiExtensionDeepMergesWithUserConfiguration(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte("{\"hoshi\":{\"chat\":{\"systemPrompt\":\"global\",\"maxInputTokens\":4096},\"ui\":{\"language\":\"en\"}}}"), 0600); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(cwd, ".pi")
	if err := os.Mkdir(projectDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "settings.json"), []byte("{\"hoshi\":{\"chat\":{\"maxInputTokens\":8192},\"ui\":{\"theme\":\"blue\"}}}"), 0600); err != nil {
		t.Fatal(err)
	}
	settings, err := Load(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if settings.MaxInput != 8192 || settings.System != "global" || settings.Language != "en" || settings.Theme != "blue" {
		t.Fatalf("project extension did not deep-merge: max=%d system=%q language=%q theme=%q", settings.MaxInput, settings.System, settings.Language, settings.Theme)
	}
}

func TestSavedRuntimeChoicesOverrideDefaultsButNotFlags(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	initial, err := Load(Options{})
	if err != nil {
		t.Fatal(err)
	}
	prefs := Store{Root: initial.StateDir, Enabled: true}
	if err := prefs.UpdateRuntimePreferences(func(p *RuntimePreferences) error {
		p.Provider = "openai"
		p.Thinking = "off"
		p.ResponseTimeout = "10m"
		limit := 2048
		p.MaxOutput = &limit
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	saved, err := Load(Options{})
	if err != nil || saved.Provider != "openai" || saved.Thinking != "off" || saved.ResponseTimeout != 10*time.Minute || saved.MaxOutput != 2048 {
		t.Fatalf("saved state: %+v, %v", saved, err)
	}
	explicit, err := Load(Options{Thinking: "on", MaxOutput: 512})
	if err != nil || explicit.Thinking != "on" || explicit.MaxOutput != 512 {
		t.Fatalf("explicit state: %+v, %v", explicit, err)
	}
	private, err := Load(Options{NoHistory: true})
	if err != nil || private.Provider != "bedrock" || private.Thinking != "off" || private.MaxInput != 4000000 || private.MaxOutput != 0 {
		t.Fatalf("private state: %+v, %v", private, err)
	}
}

func TestOpenAIResponseTimeoutConfigAndOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, tc := range []struct {
		config, override string
		want             time.Duration
	}{
		{"", "", 5 * time.Minute},
		{"[openai]\nresponse_timeout = '8m'", "", 8 * time.Minute},
		{"[openai]\nresponse_timeout = '8m'", "10m", 10 * time.Minute},
		{"[openai]\nresponse_timeout = 90", "", 0},
		{"", "0s", 0},
		{"", "2h", 0},
	} {
		writeTestFile(t, path, tc.config)
		got, err := Load(Options{ConfigPath: path, Provider: "openai", ResponseTimeout: tc.override})
		if tc.want == 0 {
			if err == nil || !strings.Contains(err.Error(), "openai.response_timeout") {
				t.Fatalf("expected timeout validation error, got %v", err)
			}
		} else if err != nil || got.ResponseTimeout != tc.want {
			t.Fatalf("timeout = %v, want %v; error = %v", got.ResponseTimeout, tc.want, err)
		}
	}
}

func TestLegacyQuery1SettingsAreIgnoredAndRemovedOnPreferenceUpdate(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, "[query1]\nenabled = true\n")
	configured, err := Load(Options{ConfigPath: path})
	if err != nil || configured.Index.Enabled {
		t.Fatalf("legacy Query-1 configuration should be ignored: %+v %v", configured, err)
	}
	prefs := Store{Root: configured.StateDir, Enabled: true}
	if err := os.MkdirAll(configured.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configured.StateDir, "runtime-preferences.json"), []byte("{\"query1_enabled\":true}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := prefs.RuntimePreferences(); err != nil {
		t.Fatalf("legacy runtime preference rejected: %v", err)
	}
	if err := prefs.UpdateRuntimePreferences(func(p *RuntimePreferences) error { p.LegacyEco = new(bool); return nil }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(configured.StateDir, "runtime-preferences.json"))
	if err != nil || strings.Contains(string(data), "query1_enabled") {
		t.Fatalf("legacy setting was not removed: %s, %v", data, err)
	}
}

func TestThinkingConfigAndOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, tc := range []struct{ config, override, want string }{
		{"", "", "off"},
		{"[chat]\nthinking = 'off'", "", "off"},
		{"[chat]\nthinking = 'on'", "off", "off"},
		{"[chat]\nthinking = 'invalid'", "", ""},
		{"", "invalid", ""},
	} {
		writeTestFile(t, path, tc.config)
		got, err := Load(Options{ConfigPath: path, Thinking: tc.override})
		if tc.want == "" {
			if err == nil {
				t.Fatal("accepted invalid thinking setting")
			}
		} else if err != nil || string(got.Thinking) != tc.want {
			t.Fatalf("thinking = %q, want %q: %v", got.Thinking, tc.want, err)
		}
	}
}

func TestLoadLegacyConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "relative-ignored")
	state := filepath.Join(home, "state")
	t.Setenv("XDG_STATE_HOME", state)
	path := filepath.Join(home, ".config", "hanashi", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, `
[aws]
region = "us-east-1"
profile = "work"
model_id = "vision"
[chat]
provider = "openai"
max_input_tokens = 314
system_prompt = "hello"
[openai]
endpoint = "HTTPS://EXAMPLE.COM:0443/v1/chat/completions"
model_id = "vision"
stream = false
[models.vision]
id = "example/model:latest"
vision = false
input_per_million = 1
output_per_million = 2.5
[history]
save_images = true
[ui]
language = "ja"
`)
	got, err := Load(Options{Region: "us-west-2", MaxOutput: 200})
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "openai" || got.Endpoint != "https://example.com/v1/chat/completions" || got.Stream ||
		got.Region != "us-west-2" || got.Profile != "work" || got.Model != "example/model:latest" || got.Language != "ja" ||
		got.System != "hello" || got.MaxInput != 314 || got.MaxOutput != 200 || got.MaxEdge != 2000 || got.MaxBytes != 3538943 ||
		!got.History || !got.SaveImages || got.StateDir != filepath.Join(state, "hoshi") ||
		got.ConversationDir != filepath.Join(state, "hoshi-openai-23269077e6e4e6e463ef9118") {
		t.Fatalf("settings: %+v", got)
	}
	m := got.ModelInfo(got.Model)
	if m.ID != got.Model || m.Vision == nil || *m.Vision || m.InputPerMillion == nil || *m.InputPerMillion != 1 || m.OutputPerMillion == nil || *m.OutputPerMillion != 2.5 {
		t.Fatalf("model: %+v", m)
	}
	if id, err := got.ResolveModel("vision"); id != got.Model || err != nil {
		t.Fatalf("alias: %q, %v", id, err)
	}
	if _, err := got.ResolveModel("arn:aws:bedrock:us-east-1:1:prompt/foo"); err == nil {
		t.Fatal("accepted prompt ARN")
	}
	if m := got.ModelInfo("unknown"); m.ID != "unknown" || m.Vision != nil {
		t.Fatalf("unknown model: %+v", m)
	}
}

func TestLoadRejectsInvalidSettingsWithoutLeakingValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.toml")
	for _, text := range []string{
		"[aws]\napi_key = 'DO_NOT_PRINT'", "[chat]\nmax_input_tokens = true", "[history]\nsave_images = 1",
		"[images]\nmax_bytes = 3999999", "[models.bad]\nid = 'a'\ninput_per_million = 1",
		"[models.bad]\nid = 'a'\ninput_per_million = inf\noutput_per_million = 1", "[aws]\nregion = 'us-east-1.evil.example'",
		"[ui]\nlanguage = 'fr'", "[openai]\nendpoint = 'https://DO_NOT_PRINT@example.com/v1/chat/completions'",
		"[openai]\nendpoint = 'http://example.com/v1/chat/completions'", "[models.one]\nid = 'a'\n[models.two]\nid = 'a'",
		"[aws]\nregion = 'DO_NOT_PRINT", "[aws]\nprofile = '''   '''", "[models]\nbad = []",
	} {
		writeTestFile(t, path, text)
		if _, err := Load(Options{ConfigPath: path}); err == nil || strings.Contains(err.Error(), "DO_NOT_PRINT") {
			t.Fatalf("expected sanitized error, got %v for fixture %q", err, text)
		}
	}
	if _, err := Load(Options{ConfigPath: path + ".missing"}); err == nil {
		t.Fatal("explicit missing config accepted")
	}
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadKeepsExistingPreferencesAndEndpointHistory(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const endpoint = "https://example.com/v1/chat/completions"
	legacy := filepath.Join(state, "hanashi")
	history := filepath.Join(state, "hanashi-openai-23269077e6e4e6e463ef9118")
	for _, dir := range []string{legacy, history} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	settings, err := Load(Options{Provider: "openai", Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	if settings.StateDir != legacy || settings.ConversationDir != history {
		t.Fatalf("lost legacy paths: %q, %q", settings.StateDir, settings.ConversationDir)
	}
	settings, err = settings.WithOpenAIEndpoint("https://another.example.com/v1/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(settings.ConversationDir), "hanashi-openai-") {
		t.Fatalf("unexpected new path: %q", settings.ConversationDir)
	}
}

func TestLoadKeepsExistingLegacyDirectories(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	state := t.TempDir()
	config := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", config)
	legacyState := filepath.Join(state, "hanashi")
	legacyConfig := filepath.Join(config, "hanashi")
	for _, dir := range []string{legacyState, legacyConfig} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	settings, err := Load(Options{Provider: "openai", Endpoint: "https://example.com/v1/chat/completions"})
	if err != nil {
		t.Fatal(err)
	}
	if settings.StateDir != legacyState {
		t.Fatalf("state dir = %q", settings.StateDir)
	}
	if err := os.WriteFile(filepath.Join(legacyConfig, "config.toml"), []byte("[chat]\nprovider = \"openai\"\n[openai]\nmodel_id = \"legacy-model\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	settings, err = Load(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if settings.Model != "legacy-model" {
		t.Fatalf("legacy config model = %q", settings.Model)
	}
}

func TestIndexConfigAndValidation(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, `
[index]
enabled = true
endpoint = "https://example.com/v1/embeddings"
model = "text-embedding-3-small"
api_key_env = "TEST_EMBEDDING_KEY"
top_k = 3
max_chars = 4000
max_files = 50
max_file_bytes = 131072
`)
	got, err := Load(Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Index.Enabled || got.Index.Endpoint != "https://example.com/v1/embeddings" || got.Index.Model != "text-embedding-3-small" ||
		got.Index.APIKeyEnv != "TEST_EMBEDDING_KEY" || got.Index.TopK != 3 || got.Index.MaxChars != 4000 ||
		got.Index.MaxFiles != 50 || got.Index.MaxFileBytes != 131072 {
		t.Fatalf("index settings: %+v", got.Index)
	}

	writeTestFile(t, path, "")
	got, err = Load(Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if got.Index.Enabled || got.Index.Endpoint != "" || got.Index.Model != "" || got.Index.TopK != 6 ||
		got.Index.MaxChars != 6000 || got.Index.MaxFiles != 2000 || got.Index.MaxFileBytes != 262144 {
		t.Fatalf("index defaults: %+v", got.Index)
	}

	writeTestFile(t, path, "[index]\nendpoint = 'https://example.com/v1/embeddings'\nmodel = 'm'")
	got, err = Load(Options{ConfigPath: path})
	if err != nil || !got.Index.Enabled {
		t.Fatalf("endpoint and model should enable index: %+v, %v", got.Index, err)
	}
	writeTestFile(t, path, "[index]\nenabled = false\nendpoint = 'https://example.com/v1/embeddings'\nmodel = 'm'")
	got, err = Load(Options{ConfigPath: path})
	if err != nil || got.Index.Enabled {
		t.Fatalf("explicit enabled=false was ignored: %+v, %v", got.Index, err)
	}

	writeTestFile(t, path, "[index]\nenabled = true")
	got, err = Load(Options{ConfigPath: path})
	if err != nil || !got.Index.Enabled || got.Index.Endpoint != "" {
		t.Fatalf("expected managed local index: %+v, %v", got.Index, err)
	}

	for _, text := range []string{
		"[index]\nenabled = true\nendpoint = 'https://example.com/v1/chat/completions'\nmodel = 'm'",
		"[index]\nenabled = true\nendpoint = 'http://example.com/v1/embeddings'\nmodel = 'm'",
		"[index]\nenabled = true\nendpoint = 'https://example.com/v1/embeddings'\nmodel = 'm'\napi_key_env = 'not valid'",
		"[index]\ntop_k = 0",
		"[index]\nmax_chars = 500",
		"[index]\nmax_files = 0",
		"[index]\nmax_file_bytes = 1000",
	} {
		writeTestFile(t, path, text)
		if _, err := Load(Options{ConfigPath: path}); err == nil {
			t.Fatalf("accepted invalid index config %q", text)
		}
	}
}

func TestReadOutsideDefaultAndOverride(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, "")
	got, err := Load(Options{ConfigPath: path})
	if err != nil || !got.ReadOutside {
		t.Fatalf("read_outside default: %+v, %v", got.ReadOutside, err)
	}
	got, err = Load(Options{ConfigPath: path, NoReadOutside: true})
	if err != nil || got.ReadOutside {
		t.Fatalf("--no-read-outside was ignored: %+v, %v", got.ReadOutside, err)
	}
	writeTestFile(t, path, "[chat]\nread_outside = false")
	got, err = Load(Options{ConfigPath: path})
	if err != nil || got.ReadOutside {
		t.Fatalf("chat.read_outside=false was ignored: %+v, %v", got.ReadOutside, err)
	}
}

func TestSearchConfigDefaultsAndValidation(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("TAVILY_API_KEY", "")
	t.Setenv("BRAVE_API_KEY", "")
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, "")
	got, err := Load(Options{ConfigPath: path})
	if err != nil || got.Search.Enabled || got.Search.Provider != "" || got.Search.MaxResults != 5 || got.Search.Timeout != 20*time.Second {
		t.Fatalf("search defaults: %+v, %v", got.Search, err)
	}

	writeTestFile(t, path, "[search]\nprovider = 'tavily'")
	got, err = Load(Options{ConfigPath: path})
	if err != nil || !got.Search.Enabled || got.Search.Endpoint != "https://api.tavily.com/search" ||
		got.Search.APIKeyEnv != "TAVILY_API_KEY" || got.Search.MaxResults != 5 {
		t.Fatalf("tavily defaults: %+v, %v", got.Search, err)
	}

	writeTestFile(t, path, "[search]\nprovider = 'searxng'\nendpoint = 'https://search.example.com/search'\nmax_results = 3\ntimeout = '30s'")
	got, err = Load(Options{ConfigPath: path})
	if err != nil || !got.Search.Enabled || got.Search.Provider != "searxng" || got.Search.Endpoint != "https://search.example.com/search" ||
		got.Search.MaxResults != 3 || got.Search.Timeout != 30*time.Second {
		t.Fatalf("searxng config: %+v, %v", got.Search, err)
	}

	t.Setenv("TAVILY_API_KEY", "test-key")
	writeTestFile(t, path, "")
	got, err = Load(Options{ConfigPath: path})
	if err != nil || !got.Search.Enabled || got.Search.Provider != "tavily" {
		t.Fatalf("env auto-detect: %+v, %v", got.Search, err)
	}
	t.Setenv("TAVILY_API_KEY", "")

	for _, text := range []string{
		"[search]\nenabled = true",
		"[search]\nprovider = 'google'",
		"[search]\nprovider = 'tavily'\ntimeout = '2s'",
		"[search]\nprovider = 'tavily'\nmax_results = 0",
		"[search]\nprovider = 'tavily'\nendpoint = 'https://user@example.com/search'",
		"[search]\nprovider = 'searxng'",
	} {
		writeTestFile(t, path, text)
		if _, err := Load(Options{ConfigPath: path}); err == nil {
			t.Fatalf("accepted invalid search config %q", text)
		}
	}
}

func TestOutputLimitDefaultAndMigration(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, tc := range []struct {
		input        string
		explicitZero bool
		want         int
	}{
		{"[chat]\nmax_output_tokens = 256000\n", false, 0},
		{"[chat]\nmax_output_tokens = 900\n", false, 900},
		{"[chat]\nmax_output_tokens = 900\n", true, 0},
	} {
		if err := os.WriteFile(path, []byte(tc.input), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := Load(Options{ConfigPath: path, MaxOutputSet: tc.explicitZero})
		if err != nil || got.MaxOutput != tc.want {
			t.Fatalf("%q: limit=%d want=%d, err=%v", tc.input, got.MaxOutput, tc.want, err)
		}
	}
}

func TestWebServiceConfigAndRuntimePreference(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, "[chat]\nprovider = \"openai\"\n[openai]\nmodel_id = \"test.model\"\n[web]\nenabled = true\naddress = \"127.0.0.1:9876\"\n")
	cfg, err := Load(Options{ConfigPath: path})
	if err != nil || !cfg.WebEnabled || cfg.WebAddr != "127.0.0.1:9876" {
		t.Fatalf("web config: %+v %v", cfg, err)
	}
	prefs := Store{Root: cfg.StateDir, Enabled: true}
	if err := prefs.UpdateRuntimePreferences(func(p *RuntimePreferences) error {
		enabled := true
		p.WebEnabled = &enabled
		p.WebAddr = "127.0.0.1:8765"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(Options{ConfigPath: path})
	if err != nil || !reloaded.WebEnabled || reloaded.WebAddr != "127.0.0.1:8765" {
		t.Fatalf("runtime web prefs: %+v %v", reloaded, err)
	}
}

func TestVimModeConfigAndRuntimePreference(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	initial, err := Load(Options{})
	if err != nil || initial.VimMode {
		t.Fatalf("default Vim mode = %v, error = %v", initial.VimMode, err)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, "[ui]\nvim_mode = true\n")
	configured, err := Load(Options{ConfigPath: path})
	if err != nil || !configured.VimMode {
		t.Fatalf("configured Vim mode = %v, error = %v", configured.VimMode, err)
	}
	prefs := Store{Root: configured.StateDir, Enabled: true}
	disabled := false
	if err := prefs.UpdateRuntimePreferences(func(p *RuntimePreferences) error {
		p.VimMode = &disabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	saved, err := Load(Options{ConfigPath: path})
	if err != nil || saved.VimMode {
		t.Fatalf("saved Vim mode = %v, error = %v", saved.VimMode, err)
	}
}
