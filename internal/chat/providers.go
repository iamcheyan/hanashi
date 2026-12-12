package chat

import (
	"os"
	"strings"
)

// Provider records credential sources, never credential values.
type Provider struct {
	Name     string
	Endpoint string
	KeyEnv   string
	BaseEnv  string
	Model    string
}

var providers = []Provider{
	{"Anthropic", "https://api.anthropic.com/v1/chat/completions", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "claude-sonnet-4-6"},
	{"OpenAI", "https://api.openai.com/v1/chat/completions", "OPENAI_API_KEY", "OPENAI_BASE_URL", "gpt-4.1-mini"},
	{"Gemini", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", "GEMINI_API_KEY", "GEMINI_BASE_URL", "gemini-2.5-flash"},
	{"DeepSeek", "https://api.deepseek.com/chat/completions", "DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL", "deepseek-chat"},
	{"OpenRouter", "https://openrouter.ai/api/v1/chat/completions", "OPENROUTER_API_KEY", "OPENROUTER_BASE_URL", "openai/gpt-4.1-mini"},
	{"Groq", "https://api.groq.com/openai/v1/chat/completions", "GROQ_API_KEY", "GROQ_BASE_URL", "llama-3.3-70b-versatile"},
	{"Mistral", "https://api.mistral.ai/v1/chat/completions", "MISTRAL_API_KEY", "MISTRAL_BASE_URL", "mistral-small-latest"},
	{"xAI", "https://api.x.ai/v1/chat/completions", "XAI_API_KEY", "XAI_BASE_URL", "grok-3-mini"},
	{"Moonshot", "https://api.moonshot.ai/v1/chat/completions", "MOONSHOT_API_KEY", "MOONSHOT_BASE_URL", "kimi-k2.5"},
	{"Together", "https://api.together.xyz/v1/chat/completions", "TOGETHER_API_KEY", "TOGETHER_BASE_URL", "meta-llama/Llama-3.3-70B-Instruct-Turbo"},
	{"Fireworks", "https://api.fireworks.ai/inference/v1/chat/completions", "FIREWORKS_API_KEY", "FIREWORKS_BASE_URL", "accounts/fireworks/models/llama-v3p3-70b-instruct"},
	{"Cerebras", "https://api.cerebras.ai/v1/chat/completions", "CEREBRAS_API_KEY", "CEREBRAS_BASE_URL", "llama3.1-8b"},
	{"NVIDIA", "https://integrate.api.nvidia.com/v1/chat/completions", "NVIDIA_API_KEY", "NVIDIA_BASE_URL", "meta/llama-3.3-70b-instruct"},
	{"SiliconFlow", "https://api.siliconflow.cn/v1/chat/completions", "SILICONFLOW_API_KEY", "SILICONFLOW_BASE_URL", "Qwen/Qwen2.5-7B-Instruct"},
	{"DashScope", "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions", "DASHSCOPE_API_KEY", "DASHSCOPE_BASE_URL", "qwen-plus"},
	{"Z.AI", "https://api.z.ai/api/paas/v4/chat/completions", "ZAI_API_KEY", "ZAI_BASE_URL", "glm-4.5"},
}

func (p Provider) apiKey() string { return strings.TrimSpace(os.Getenv(p.KeyEnv)) }

func configuredProvider(p Provider) (Provider, bool) {
	if base := strings.TrimSpace(os.Getenv(p.BaseEnv)); base != "" {
		p.Endpoint = strings.TrimRight(base, "/")
		if !strings.HasSuffix(p.Endpoint, "/chat/completions") {
			p.Endpoint += "/chat/completions"
		}
	}
	return p, parseEndpoint(p.Endpoint) != nil
}

// AvailableProviders refreshes exported credentials whenever the picker opens.
func AvailableProviders() []Provider {
	var result []Provider
	for _, entry := range providers {
		p, valid := configuredProvider(entry)
		if selected, ok := ProviderForEndpoint(p.Endpoint); valid && ok && selected.KeyEnv == p.KeyEnv && p.apiKey() != "" {
			result = append(result, p)
		}
	}
	return result
}

// ProviderForEndpoint scopes credential lookup to an exact configured endpoint.
func ProviderForEndpoint(endpoint string) (Provider, bool) {
	var fallback Provider
	for _, entry := range providers {
		p, valid := configuredProvider(entry)
		if valid && p.Endpoint == endpoint {
			if p.apiKey() != "" {
				return p, true
			}
			if fallback.Name == "" {
				fallback = p
			}
		}
	}
	return fallback, fallback.Name != ""
}

// PiProviderEndpoint resolves a Pi provider ID to Hoshi's OpenAI-compatible
// transport endpoint, even when the corresponding API key is not configured.
func PiProviderEndpoint(name string) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(name))
	aliases := map[string]string{
		"anthropic": "anthropic", "openai": "openai", "google": "gemini", "gemini": "gemini",
		"deepseek": "deepseek", "openrouter": "openrouter", "groq": "groq", "mistral": "mistral",
		"xai": "xai", "moonshotai": "moonshot", "moonshotai-cn": "moonshot", "moonshot": "moonshot",
		"together": "together", "fireworks": "fireworks", "cerebras": "cerebras", "nvidia": "nvidia",
		"siliconflow": "siliconflow", "alibaba": "dashscope", "zai": "z.ai",
	}
	name = aliases[id]
	if name == "" {
		return "", false
	}
	for _, provider := range providers {
		if strings.EqualFold(provider.Name, name) {
			configured, ok := configuredProvider(provider)
			return configured.Endpoint, ok
		}
	}
	return "", false
}
