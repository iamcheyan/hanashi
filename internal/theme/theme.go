// Package theme defines Hoshi's terminal color roles.
//
// A theme stores raw SGR parameters ("1;35", "38;5;110") rather than complete
// escape sequences, so callers keep control of the reset they emit. The active
// theme is process-wide UI state: it is set once at startup and may change at
// runtime from /theme.
package theme

import (
	"sort"
	"strings"
	"sync"
)

// Theme is one complete UI palette. Every field is an SGR parameter string
// without the surrounding escape sequence; an empty value means "terminal
// default".
type Theme struct {
	Name string

	// Chrome: prompts, headings, hints and status text.
	Prompt  string
	Accent  string
	Info    string
	Muted   string
	Success string
	Error   string
	Warning string

	// Tool output: ordinary tool names and the XERJ/semantic-search accent.
	Tool       string
	ToolAccent string

	// Markdown reply rendering.
	MarkdownMuted   string
	MarkdownMarker  string
	MarkdownHeading string
	MarkdownLink    string
	MarkdownCode    string
	MarkdownString  string

	// File change preview.
	DiffAdded   string
	DiffRemoved string
	DiffContext string

	// FocusBG paints the selected row in the reader; NoticeFG/NoticeBG fill a
	// floating notification; FooterFG/FooterBG paint the pinned status bar.
	// Background fills the full-screen surface; empty leaves the terminal
	// default. Only full-screen themes set it.
	Foreground     string
	MenuFG         string
	MenuBG         string
	MenuSelectedFG string
	MenuSelectedBG string
	Background     string
	FocusBG        string
	NoticeFG       string
	NoticeBG       string
	FooterFG       string
	FooterBG       string
}

// Default reproduces Hoshi's original palette.
func Default() Theme {
	return Theme{
		Name:   "default",
		Prompt: "1;35", Accent: "1;35", Info: "36", Muted: "90",
		Success: "32", Error: "31", Warning: "33",
		Tool: "36", ToolAccent: "35",
		MarkdownMuted: "38;5;248", MarkdownMarker: "38;5;141", MarkdownHeading: "38;5;221",
		MarkdownLink: "38;5;111", MarkdownCode: "38;5;114", MarkdownString: "38;5;186",
		DiffAdded: "32", DiffRemoved: "31", DiffContext: "90",
		FocusBG: "48;2;48;64;52", NoticeFG: "38;2;230;236;230", NoticeBG: "48;2;48;64;52",
	}
}

// Blue follows Vim's built-in blue colorscheme: a dark background with blue
// chrome, yellow headings and statement text, cyan types and links, and blue
// status/selection surfaces.
func Blue() Theme {
	return Theme{
		Name:   "blue",
		Prompt: "1;38;5;39", Accent: "1;38;5;39", Info: "38;5;51", Muted: "38;5;110",
		Success: "38;5;84", Error: "38;5;203", Warning: "38;5;226",
		Tool: "38;5;45", ToolAccent: "38;5;33",
		MarkdownMuted: "38;5;110", MarkdownMarker: "38;5;33", MarkdownHeading: "38;5;226",
		MarkdownLink: "38;5;45", MarkdownCode: "38;5;87", MarkdownString: "38;5;117",
		DiffAdded: "38;5;231;48;5;19", DiffRemoved: "38;5;231;48;5;53", DiffContext: "38;5;110",
		Foreground: "38;2;255;215;0", Background: "48;2;0;0;135",
		MenuFG: "38;2;255;255;255", MenuBG: "48;2;0;135;135",
		MenuSelectedFG: "38;2;0;135;135", MenuSelectedBG: "48;2;255;255;255",
		FocusBG: "48;2;0;95;175", NoticeFG: "38;2;255;255;255", NoticeBG: "48;2;0;135;135",
		FooterFG: "38;2;255;215;0", FooterBG: "48;2;0;0;135",
	}
}

var catalog = map[string]func() Theme{"default": Default, "blue": Blue}

// Names lists available themes in stable order, default first.
func Names() []string {
	names := make([]string, 0, len(catalog))
	for name := range catalog {
		if name != "default" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return append([]string{"default"}, names...)
}

// Lookup resolves a theme name case-insensitively.
func Lookup(name string) (Theme, bool) {
	factory, ok := catalog[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return Default(), false
	}
	return factory(), true
}

var (
	mu      sync.RWMutex
	current = Default()
)

// Current returns the active theme. Rendering code may call it per row.
func Current() Theme {
	mu.RLock()
	defer mu.RUnlock()
	return current
}

// Set activates a named theme and reports whether the name is known.
func Set(name string) bool {
	found, ok := Lookup(name)
	if !ok {
		return false
	}
	SetTheme(found)
	return true
}

// SetTheme activates an explicit palette.
func SetTheme(t Theme) {
	mu.Lock()
	current = t
	mu.Unlock()
}
