package store

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	pisession "github.com/iamcheyan/hoshi/internal/session"
)

const maxPiModelsJSONBytes = 4 << 20

// PiImageResizeProfile contains the Pi model's partial image resize settings.
type PiImageResizeProfile struct {
	MaxWidth    *int `json:"maxWidth"`
	MaxHeight   *int `json:"maxHeight"`
	MaxBytes    *int `json:"maxBytes"`
	JPEGQuality *int `json:"jpegQuality"`
}

type piModelsConfig struct {
	Providers map[string]struct {
		Models []struct {
			ID          string `json:"id"`
			InputLimits struct {
				Images struct {
					Resize *PiImageResizeProfile `json:"resize"`
				} `json:"images"`
			} `json:"inputLimits"`
		} `json:"models"`
		ModelOverrides map[string]struct {
			InputLimits struct {
				Images struct {
					Resize *PiImageResizeProfile `json:"resize"`
				} `json:"images"`
			} `json:"inputLimits"`
		} `json:"modelOverrides"`
	} `json:"providers"`
}

// LoadPiImageResizeProfile reads and merges the selected model's Pi resize profile.
func LoadPiImageResizeProfile(provider, model string) (PiImageResizeProfile, bool) {
	if provider == "" || model == "" {
		return PiImageResizeProfile{}, false
	}
	path := filepath.Join(pisession.AgentDir(), "models.json")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPiModelsJSONBytes {
		return PiImageResizeProfile{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return PiImageResizeProfile{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPiModelsJSONBytes+1))
	if err != nil || len(data) > maxPiModelsJSONBytes {
		return PiImageResizeProfile{}, false
	}
	var config piModelsConfig
	if json.Unmarshal([]byte(stripPiJSONComments(strings.TrimPrefix(string(data), "\ufeff"))), &config) != nil {
		return PiImageResizeProfile{}, false
	}
	providerConfig, ok := config.Providers[provider]
	if !ok {
		return PiImageResizeProfile{}, false
	}
	var profile PiImageResizeProfile
	for _, definition := range providerConfig.Models {
		if definition.ID == model && definition.InputLimits.Images.Resize != nil {
			profile = *definition.InputLimits.Images.Resize
			break
		}
	}
	if override := providerConfig.ModelOverrides[model].InputLimits.Images.Resize; override != nil {
		mergePiImageResizeProfile(&profile, *override)
	}
	if profile.MaxWidth == nil && profile.MaxHeight == nil && profile.MaxBytes == nil && profile.JPEGQuality == nil {
		return PiImageResizeProfile{}, false
	}
	if !validPiImageResizeProfile(profile) {
		return PiImageResizeProfile{}, false
	}
	return profile, true
}

func mergePiImageResizeProfile(base *PiImageResizeProfile, override PiImageResizeProfile) {
	if override.MaxWidth != nil {
		base.MaxWidth = override.MaxWidth
	}
	if override.MaxHeight != nil {
		base.MaxHeight = override.MaxHeight
	}
	if override.MaxBytes != nil {
		base.MaxBytes = override.MaxBytes
	}
	if override.JPEGQuality != nil {
		base.JPEGQuality = override.JPEGQuality
	}
}

func validPiImageResizeProfile(profile PiImageResizeProfile) bool {
	return (profile.MaxWidth == nil || *profile.MaxWidth > 0) &&
		(profile.MaxHeight == nil || *profile.MaxHeight > 0) &&
		(profile.MaxBytes == nil || *profile.MaxBytes > 0) &&
		(profile.JPEGQuality == nil || *profile.JPEGQuality >= 1 && *profile.JPEGQuality <= 100)
}

func stripPiJSONComments(data string) string {
	var out strings.Builder
	out.Grow(len(data))
	inString, escaped := false, false
	comment := byte(0)
	for i := 0; i < len(data); i++ {
		c := data[i]
		if comment == '/' {
			if c == '\n' {
				comment = 0
				out.WriteByte(c)
			}
			continue
		}
		if comment == '*' {
			if c == '*' && i+1 < len(data) && data[i+1] == '/' {
				comment = 0
				i++
				out.WriteByte(' ')
			} else if c == '\n' {
				out.WriteByte('\n')
			}
			continue
		}
		if inString {
			out.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(data) && (data[i+1] == '/' || data[i+1] == '*') {
			comment = data[i+1]
			i++
			continue
		}
		out.WriteByte(c)
	}
	return stripPiTrailingCommas(out.String())
}

func stripPiTrailingCommas(data string) string {
	var out strings.Builder
	out.Grow(len(data))
	inString, escaped := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(data) && (data[j] == ' ' || data[j] == '\n' || data[j] == '\r' || data[j] == '\t') {
				j++
			}
			if j < len(data) && (data[j] == '}' || data[j] == ']') {
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.String()
}
