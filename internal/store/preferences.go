package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/theme"
)

const preferencesName = "runtime-preferences.json"
const maxPreferencesBytes = 16 * 1024

// RuntimePreferences contains validated runtime settings safe to persist in
// the shared state directory. Model and UI language are stored elsewhere.
type RuntimePreferences struct {
	Provider            string `json:"provider,omitempty"`
	Endpoint            string `json:"endpoint,omitempty"`
	Region              string `json:"region,omitempty"`
	Profile             string `json:"profile,omitempty"`
	Thinking            string `json:"thinking,omitempty"`
	ResponseTimeout     string `json:"response_timeout,omitempty"`
	MaxInput            int    `json:"max_input,omitempty"`
	MaxOutput           *int   `json:"max_output,omitempty"`
	SaveImages          *bool  `json:"save_images,omitempty"`
	Stream              *bool  `json:"stream,omitempty"`
	Tools               *bool  `json:"tools,omitempty"`
	LegacyEco           *bool  `json:"eco,omitempty"`
	IndexEnabled        *bool  `json:"index_enabled,omitempty"`
	LegacyQuery1Enabled *bool  `json:"query1_enabled,omitempty"`
	VimMode             *bool  `json:"vim_mode,omitempty"`
	Style               string `json:"style,omitempty"`
	Harness             string `json:"harness,omitempty"`
	Theme               string `json:"theme,omitempty"`
	MaxEdge             int    `json:"max_edge,omitempty"`
	MaxBytes            int    `json:"max_bytes,omitempty"`
	WebEnabled          *bool  `json:"web_enabled,omitempty"`
	WebAddr             string `json:"web_addr,omitempty"`
	WebPiSessions       *bool  `json:"web_pi_sessions,omitempty"`
}

var profileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// RuntimePreferences loads the validated shared runtime preferences. It does
// not create the state directory or lock file when no preferences exist.
func (s Store) RuntimePreferences() (RuntimePreferences, error) {
	if !s.Enabled {
		return RuntimePreferences{}, nil
	}
	dir, err := s.openRoot(false)
	if errors.Is(err, os.ErrNotExist) {
		return RuntimePreferences{}, nil
	}
	if err != nil {
		return RuntimePreferences{}, errors.New("cannot read runtime preferences")
	}
	defer dir.Close()
	lock, err := lockPreferences(dir, false)
	if err != nil {
		return RuntimePreferences{}, errors.New("cannot read runtime preferences")
	}
	if lock != nil {
		defer unlockPreferences(lock)
	}
	prefs, err := readPreferences(dir)
	if err != nil {
		return RuntimePreferences{}, errors.New("invalid runtime preferences")
	}
	return prefs, nil
}

// UpdateRuntimePreferences applies and atomically persists a validated update.
// The exclusive flock covers reading, callback mutation, validation and rename.
func (s Store) UpdateRuntimePreferences(update func(*RuntimePreferences) error) error {
	if !s.Enabled {
		return nil
	}
	if update == nil {
		return errors.New("invalid runtime preferences update")
	}
	dir, err := s.openRoot(true)
	if err != nil {
		return errors.New("cannot update runtime preferences")
	}
	defer dir.Close()
	lock, err := lockPreferences(dir, true)
	if err != nil {
		return errors.New("cannot update runtime preferences")
	}
	defer unlockPreferences(lock)
	prefs, err := readPreferences(dir)
	if err != nil {
		return errors.New("invalid runtime preferences")
	}
	if err := update(&prefs); err != nil {
		return errors.New("invalid runtime preferences update")
	}
	prefs.LegacyQuery1Enabled = nil
	prefs.LegacyEco = nil
	if err := validatePreferences(prefs); err != nil {
		return errors.New("invalid runtime preferences")
	}
	data, err := json.Marshal(prefs)
	if err != nil || len(data) > maxPreferencesBytes {
		return errors.New("invalid runtime preferences")
	}
	if err := atomicWrite(dir, preferencesName, append(data, '\n')); err != nil {
		return errors.New("cannot update runtime preferences")
	}
	return nil
}

func readPreferences(dir *os.File) (RuntimePreferences, error) {
	f, err := openRegular(dir, preferencesName, storeRead)
	if errors.Is(err, os.ErrNotExist) {
		return RuntimePreferences{}, nil
	}
	if err != nil {
		return RuntimePreferences{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPreferencesBytes+1))
	if err != nil || len(data) > maxPreferencesBytes {
		return RuntimePreferences{}, errors.New("invalid data")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var prefs RuntimePreferences
	if err := dec.Decode(&prefs); err != nil {
		return RuntimePreferences{}, errors.New("invalid data")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return RuntimePreferences{}, errors.New("invalid data")
	}
	if err := validatePreferences(prefs); err != nil {
		return RuntimePreferences{}, err
	}
	return prefs, nil
}

func validatePreferences(p RuntimePreferences) error {
	if p.Provider != "" && p.Provider != "bedrock" && p.Provider != "openai" && p.Provider != chat.NPUProvider {
		return errors.New("invalid provider")
	}
	if p.Endpoint != "" {
		canonical, err := canonicalEndpoint(p.Endpoint)
		if err != nil || canonical != p.Endpoint {
			return errors.New("invalid endpoint")
		}
	}
	if p.Region != "" && !regionRE.MatchString(p.Region) {
		return errors.New("invalid region")
	}
	if p.Profile != "" && !profileRE.MatchString(p.Profile) {
		return errors.New("invalid profile")
	}
	if p.Thinking != "" && p.Thinking != "auto" && p.Thinking != "on" && p.Thinking != "off" {
		return errors.New("invalid thinking mode")
	}
	if p.WebAddr != "" && !authorityRE.MatchString(p.WebAddr) {
		return errors.New("invalid web address")
	}
	if p.Harness != "" && !ValidHarness(p.Harness) {
		return errors.New("invalid harness mode")
	}
	if p.Style != "" && !ValidStyle(p.Style) {
		return errors.New("invalid style mode")
	}
	if p.Theme != "" {
		if _, ok := theme.Lookup(p.Theme); !ok {
			return errors.New("invalid theme")
		}
	}
	if p.ResponseTimeout != "" {
		d, err := time.ParseDuration(p.ResponseTimeout)
		if err != nil || d < time.Second || d > time.Hour {
			return errors.New("invalid response timeout")
		}
	}
	if p.MaxInput != 0 && (p.MaxInput < 64 || p.MaxInput > 4000000) ||
		p.MaxOutput != nil && (*p.MaxOutput < 0 || *p.MaxOutput > 2147483647) ||
		p.MaxEdge != 0 && (p.MaxEdge < 64 || p.MaxEdge > 8000) ||
		p.MaxBytes != 0 && (p.MaxBytes < 1024 || p.MaxBytes > 3750000) {
		return errors.New("invalid numeric preference")
	}
	if strings.ContainsAny(p.Profile, "\x00\n\r") {
		return errors.New("invalid profile")
	}
	return nil
}
