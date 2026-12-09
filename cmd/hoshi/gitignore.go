package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type gitignoreRule struct {
	base     string // slash-separated directory relative to workspace root, "" for root
	negate   bool
	dirOnly  bool
	anchored bool
	hasSlash bool
	re       *regexp.Regexp
}

type gitignoreMatcher struct {
	rules []gitignoreRule
}

func (m *gitignoreMatcher) loadDir(absDir, relDir string) {
	path := filepath.Join(absDir, ".gitignore")
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	base := ""
	if relDir != "" && relDir != "." {
		base = filepath.ToSlash(relDir)
	}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if rule, ok := parseGitignoreLine(base, line); ok {
			m.rules = append(m.rules, rule)
		}
	}
}

func parseGitignoreLine(base, raw string) (gitignoreRule, bool) {
	line := trimUnescapedTrailingSpaces(raw)
	if line == "" || strings.HasPrefix(line, "#") {
		return gitignoreRule{}, false
	}
	negate := false
	if strings.HasPrefix(line, "!") {
		negate = true
		line = line[1:]
	} else if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
		line = line[1:]
	}
	if line == "" {
		return gitignoreRule{}, false
	}
	dirOnly := false
	if strings.HasSuffix(line, "/") {
		dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	if line == "" {
		return gitignoreRule{}, false
	}
	anchored := false
	if strings.HasPrefix(line, "/") {
		anchored = true
		line = strings.TrimLeft(line, "/")
	}
	hasSlash := strings.Contains(line, "/")
	if hasSlash {
		anchored = true
	}
	re, err := globToRegexp(line)
	if err != nil {
		return gitignoreRule{}, false
	}
	return gitignoreRule{
		base:     base,
		negate:   negate,
		dirOnly:  dirOnly,
		anchored: anchored,
		hasSlash: hasSlash,
		re:       re,
	}, true
}

func trimUnescapedTrailingSpaces(s string) string {
	end := len(s)
	for end > 0 && s[end-1] == ' ' {
		if end >= 2 && s[end-2] == '\\' {
			// Keep escaped space and drop the backslash.
			return s[:end-2] + " "
		}
		end--
	}
	return s[:end]
}

func (m *gitignoreMatcher) ignored(relSlash string, isDir bool) bool {
	if len(m.rules) == 0 || relSlash == "" || relSlash == "." {
		return false
	}
	ignored := false
	for _, rule := range m.rules {
		if rule.dirOnly && !isDir {
			continue
		}
		sub := relSlash
		if rule.base != "" {
			prefix := rule.base + "/"
			if !strings.HasPrefix(relSlash, prefix) {
				continue
			}
			sub = relSlash[len(prefix):]
		}
		matched := false
		if rule.anchored {
			matched = rule.re.MatchString(sub)
		} else {
			baseName := sub
			if idx := strings.LastIndexByte(sub, '/'); idx >= 0 {
				baseName = sub[idx+1:]
			}
			matched = rule.re.MatchString(baseName)
		}
		if matched {
			ignored = !rule.negate
		}
	}
	return ignored
}

// compileGlob compiles a workspace glob pattern. Patterns without '/' match
// file basenames at any depth; patterns with '/' match relative slash paths.
func compileGlob(pattern string) (func(relSlash string) bool, error) {
	pattern = strings.TrimSpace(filepath.ToSlash(pattern))
	pattern = strings.TrimPrefix(pattern, "./")
	pattern = strings.TrimPrefix(pattern, "/")
	if pattern == "" {
		return nil, os.ErrInvalid
	}
	hasSlash := strings.Contains(pattern, "/")
	re, err := globToRegexp(pattern)
	if err != nil {
		return nil, err
	}
	if hasSlash {
		return func(relSlash string) bool {
			return re.MatchString(relSlash)
		}, nil
	}
	return func(relSlash string) bool {
		base := relSlash
		if idx := strings.LastIndexByte(relSlash, '/'); idx >= 0 {
			base = relSlash[idx+1:]
		}
		return re.MatchString(base)
	}, nil
}

// globToRegexp converts a glob pattern supporting *, ?, **, and [...] classes
// into an anchored regular expression matching slash-separated paths.
func globToRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '\\':
			if i+1 < len(pattern) {
				i++
				b.WriteString(regexp.QuoteMeta(string(pattern[i])))
			} else {
				b.WriteString(`\\`)
			}
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				// Collapse consecutive stars.
				for i+1 < len(pattern) && pattern[i+1] == '*' {
					i++
				}
				if i+1 < len(pattern) && pattern[i+1] == '/' {
					// "**/foo" matches both "foo" and "a/b/foo".
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			end := i + 1
			if end < len(pattern) && (pattern[end] == '!' || pattern[end] == '^') {
				end++
			}
			if end < len(pattern) && pattern[end] == ']' {
				end++
			}
			for end < len(pattern) && pattern[end] != ']' {
				end++
			}
			if end >= len(pattern) {
				b.WriteString(`\[`)
			} else {
				cls := pattern[i+1 : end]
				if strings.HasPrefix(cls, "!") {
					cls = "^" + cls[1:]
				}
				b.WriteByte('[')
				b.WriteString(cls)
				b.WriteByte(']')
				i = end
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
