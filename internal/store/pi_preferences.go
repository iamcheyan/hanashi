package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	pisession "github.com/iamcheyan/hoshi/internal/session"
)

type piCompactionTokens struct {
	ReserveTokens    *int
	KeepRecentTokens *int
}

// PiRunSettings reads the Pi preferences used by a conversation's run loop.
// Loading settings does not modify either Pi settings file.
type PiRunSettings struct {
	Images struct {
		AutoResize  *bool `json:"autoResize,omitempty"`
		BlockImages *bool `json:"blockImages,omitempty"`
	} `json:"images"`
	Compaction struct {
		piCompactionTokens
		Enabled        *bool
		ModelOverrides map[string]piCompactionTokens
	}
	Retry struct {
		Enabled         *bool
		MaxRetries      *int
		BaseDelayMs     *int
		MaxAgentDelayMs *int
	}
}

// LoadPiRunSettings applies project settings over the agent directory settings.
func LoadPiRunSettings(cwd string) PiRunSettings {
	var merged json.RawMessage = []byte("{}")
	paths := []string{filepath.Join(pisession.AgentDir(), "settings.json")}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(configHome) {
		if home, err := os.UserHomeDir(); err == nil {
			configHome = filepath.Join(home, ".config")
		}
	}
	if filepath.IsAbs(configHome) {
		paths = append(paths, filepath.Join(configHome, "hoshi", "settings.json"))
	}
	paths = append(paths, filepath.Join(cwd, ".pi", "settings.json"))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		var settings map[string]json.RawMessage
		if err == nil && len(data) <= 4<<20 && json.Unmarshal(data, &settings) == nil {
			selected := make(map[string]json.RawMessage, 2)
			for _, name := range []string{"compaction", "retry", "images"} {
				if value, exists := settings[name]; exists {
					selected[name] = value
				}
			}
			data, _ := json.Marshal(selected)
			merged = mergePiSetting(merged, data)
		}
	}
	var result PiRunSettings
	_ = json.Unmarshal(merged, &result)
	return result
}

// MergePiRunSettings overlays project or explicit settings over the effective
// global configuration without discarding inherited nested model overrides.
func MergePiRunSettings(base, overrides PiRunSettings) PiRunSettings {
	left, _ := json.Marshal(base)
	right, _ := json.Marshal(overrides)
	var merged PiRunSettings
	_ = json.Unmarshal(mergePiSetting(left, right), &merged)
	return merged
}

func mergePiSetting(base, override json.RawMessage) json.RawMessage {
	var left, right map[string]json.RawMessage
	if json.Unmarshal(base, &left) != nil || json.Unmarshal(override, &right) != nil || left == nil || right == nil {
		return override
	}
	for name, value := range right {
		left[name] = mergePiSetting(left[name], value)
	}
	data, _ := json.Marshal(left)
	return data
}

func (s PiRunSettings) BlockImages() bool {
	return s.Images.BlockImages != nil && *s.Images.BlockImages
}

func (s PiRunSettings) RetryPolicy() *chat.RetryPolicy {
	if s.Retry.Enabled != nil && !*s.Retry.Enabled {
		return nil
	}
	policy := chat.DefaultRetryPolicy()
	policy.MaxRetries = piNonnegative(s.Retry.MaxRetries, policy.MaxRetries)
	if delay := piNonnegative(s.Retry.BaseDelayMs, -1); delay >= 0 && int64(delay) <= int64((1<<63-1)/time.Millisecond) {
		policy.BaseDelay = time.Duration(delay) * time.Millisecond
	}
	if cap := piNonnegative(s.Retry.MaxAgentDelayMs, -1); cap >= 0 && int64(cap) <= int64((1<<63-1)/time.Millisecond) {
		policy.MaxDelay = time.Duration(cap) * time.Millisecond
	}
	return policy
}

func (s PiRunSettings) compactionTokens(provider, model string) (reserve, recent int) {
	override := s.Compaction.ModelOverrides[provider+"/"+model]
	reserve = piNonnegative(override.ReserveTokens, piNonnegative(s.Compaction.ReserveTokens, piCompactReserve))
	recent = piNonnegative(override.KeepRecentTokens, piNonnegative(s.Compaction.KeepRecentTokens, piKeepRecent))
	return reserve, recent
}

func piNonnegative(value *int, fallback int) int {
	if value != nil && *value >= 0 {
		return *value
	}
	return fallback
}
