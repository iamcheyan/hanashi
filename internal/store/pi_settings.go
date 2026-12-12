package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	pisession "github.com/iamcheyan/hoshi/internal/session"
)

const maxPiSettingsBytes = 4 << 20

type piSettings struct {
	PiRunSettings
	DefaultProvider      string            `json:"defaultProvider"`
	DefaultModel         string            `json:"defaultModel"`
	DefaultThinkingLevel string            `json:"defaultThinkingLevel"`
	SteeringMode         string            `json:"steeringMode"`
	FollowUpMode         string            `json:"followUpMode"`
	QueueMode            string            `json:"queueMode"`
	Theme                string            `json:"theme"`
	TUIMode              string            `json:"tuiMode"`
	SessionDir           *string           `json:"sessionDir"`
	ModelThinkingLevels  map[string]string `json:"modelThinkingLevels"`
	Hoshi                map[string]any    `json:"hoshi"`
	DefaultTools         []string          `json:"defaultTools"`
	DefaultToolsSet      bool              `json:"-"`
}

func readPiSettingsFile(path string) (map[string]json.RawMessage, error) {
	if path == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	invalid := errors.New("cannot read settings.json; expected a regular JSON object under 4 MiB")
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPiSettingsBytes {
		return nil, invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, invalid
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPiSettingsBytes+1))
	var settings map[string]json.RawMessage
	if err != nil || len(data) > maxPiSettingsBytes || json.Unmarshal(bytes.TrimPrefix(data, []byte("\uFEFF")), &settings) != nil || settings == nil {
		return nil, invalid
	}
	return settings, nil
}

func piSettingsLayers(cwd string, userPaths ...string) (map[string]json.RawMessage, map[string]json.RawMessage, error) {
	global := make(map[string]json.RawMessage)
	for _, path := range userPaths {
		layer, err := readPiSettingsFile(path)
		if err != nil {
			return nil, nil, err
		}
		for key, value := range layer {
			if key == "defaultTools" {
				global[key] = mergePiToolLists(global[key], value)
				continue
			}
			global[key] = mergePiSetting(global[key], value)
		}
	}
	project, err := readPiSettingsFile(filepath.Join(cwd, ".pi", "settings.json"))
	return global, project, err
}

func parsePiSettings(global, project map[string]json.RawMessage) (piSettings, error) {
	var settings piSettings
	for _, layer := range []map[string]json.RawMessage{global, project} {
		if raw, ok := layer["defaultTools"]; ok {
			if len(raw) == 0 || raw[0] != '[' {
				return settings, errors.New("invalid defaultTools in settings.json")
			}
			var tools []string
			if json.Unmarshal(raw, &tools) != nil {
				return settings, errors.New("invalid defaultTools in settings.json")
			}
		}
	}
	merged := make(map[string]json.RawMessage, len(global)+len(project))
	for key, value := range global {
		merged[key] = value
	}
	for key, value := range project {
		if key != "defaultTools" {
			merged[key] = mergePiSetting(merged[key], value)
		}
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return settings, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&settings) != nil {
		return settings, errors.New("invalid value in settings.json")
	}
	settings.DefaultTools, settings.DefaultToolsSet = resolvePiTools(global["defaultTools"], project["defaultTools"])
	if settings.DefaultThinkingLevel != "" && !slices.Contains([]string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}, settings.DefaultThinkingLevel) {
		return settings, errors.New("invalid defaultThinkingLevel in settings.json")
	}

	var hoshi map[string]json.RawMessage
	for _, layer := range []map[string]json.RawMessage{global, project} {
		if raw, ok := layer["hoshi"]; ok {
			mergedRaw := mergePiSetting(mustJSON(hoshi), raw)
			if err := json.Unmarshal(mergedRaw, &hoshi); err != nil || hoshi == nil {
				return settings, errors.New("invalid hoshi extension in settings.json")
			}
		}
	}
	if len(hoshi) > 0 {
		settings.Hoshi = make(map[string]any, len(hoshi))
		for key, raw := range hoshi {
			var value any
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			if err := decoder.Decode(&value); err != nil {
				return settings, errors.New("invalid hoshi extension in settings.json")
			}
			settings.Hoshi[key] = value
		}
	}
	return settings, nil
}

func mustJSON(value map[string]json.RawMessage) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}

func resolvePiTools(global, project json.RawMessage) ([]string, bool) {
	merged := mergePiToolLists(global, project)
	if len(merged) == 0 {
		return nil, false
	}
	var base []string
	if json.Unmarshal(merged, &base) != nil {
		return nil, true
	}
	plain := make([]string, 0, len(base))
	modifiers := make([]string, 0, len(base))
	for _, entry := range base {
		if piToolModifier(entry) {
			modifiers = append(modifiers, entry)
		} else if entry != "" && !slices.Contains(plain, entry) {
			plain = append(plain, entry)
		}
	}
	if len(plain) == 0 && len(modifiers) != 0 {
		plain = []string{"read", "bash", "edit", "write"}
	}
	for _, entry := range modifiers {
		name := entry[1:]
		index := slices.Index(plain, name)
		if entry[0] == '+' && index < 0 && name != "" {
			plain = append(plain, name)
		}
		if entry[0] == '-' && index >= 0 {
			plain = slices.Delete(plain, index, index+1)
		}
	}
	return plain, true
}

func mergePiToolLists(base, override json.RawMessage) json.RawMessage {
	if len(override) == 0 {
		return base
	}
	var inherited, additions []string
	if json.Unmarshal(base, &inherited) != nil || inherited == nil || json.Unmarshal(override, &additions) != nil || additions == nil {
		return override
	}
	for _, entry := range additions {
		if !piToolModifier(entry) {
			return override
		}
	}
	merged, _ := json.Marshal(append(inherited, additions...))
	return merged
}

func piToolModifier(value string) bool {
	return strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-")
}
func piUserSettingsPath() string { return filepath.Join(pisession.AgentDir(), "settings.json") }

func mergeHoshiJSON(raw map[string]any, values map[string]any) {
	normalized := normalizeHoshiConfig(values, "")
	mergeSettingsOverride(raw, normalized)
}

func normalizeHoshiConfig(values map[string]any, path string) map[string]any {
	result := make(map[string]any, len(values))
	for key, value := range values {
		name := key
		if path != "models" {
			var snake strings.Builder
			for _, c := range key {
				if unicode.IsUpper(c) {
					snake.WriteByte('_')
				}
				snake.WriteRune(unicode.ToLower(c))
			}
			name = snake.String()
		}
		switch value := value.(type) {
		case map[string]any:
			result[name] = normalizeHoshiConfig(value, name)
		case json.Number:
			if number, err := value.Int64(); err == nil {
				result[name] = number
			} else if number, err := value.Float64(); err == nil {
				result[name] = number
			} else {
				result[name] = value
			}
		default:
			result[name] = value
		}
	}
	return result
}
