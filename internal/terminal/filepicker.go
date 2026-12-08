package terminal

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// List one directory at a time so opening @ never walks the entire project.
func fileChoices(query string) ([]string, error) {
	dir, partial := filepath.Split(query)
	entries, err := os.ReadDir(filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(partial, ".") {
			continue
		}
		if strings.IndexFunc(name, unicode.IsControl) >= 0 || !strings.Contains(strings.ToLower(name), strings.ToLower(partial)) {
			continue
		}
		path := dir + name
		if entry.IsDir() {
			path += string(filepath.Separator)
		} else if !entry.Type().IsRegular() {
			continue
		}
		matches = append(matches, path)
	}
	return matches, nil
}

func (e *Editor) pickFile(s *screen) (string, bool, error) {
	query := ""
	selected := 0
	dirty := true
	var choices []string
	var listErr error
	for {
		if dirty {
			choices, listErr = fileChoices(query)
			selected = 0
			dirty = false
		}
		view := cellsFor(query)
		pos := len(view)
		start := max(0, selected-4)
		var lines strings.Builder
		if listErr != nil {
			lines.WriteString("\n目录不可读 · Esc 取消")
		} else if len(choices) == 0 {
			lines.WriteString("\n没有匹配项 · Esc 取消")
		}
		for i := start; i < min(start+5, len(choices)); i++ {
			marker := "  "
			if i == selected {
				marker = "❯ "
			}
			fmt.Fprintf(&lines, "\n%s%s", marker, choices[i])
		}
		view = append(view, cellsFor(lines.String())...)
		if err := s.redraw("@ ", view, pos, nil); err != nil {
			return "", false, err
		}
		k, t, err := e.input.next()
		if err != nil {
			return "", false, err
		}
		switch k {
		case keyText, keyPaste:
			if strings.IndexFunc(t, unicode.IsControl) >= 0 || len(query)+len(t) > 4096 {
				continue
			}
			query += t
			dirty = true
		case keyUp, 16:
			selected = max(0, selected-1)
		case keyDown, 14:
			selected = max(0, min(len(choices)-1, selected+1))
		case 8, 127:
			if query == "" {
				return "", false, nil
			}
			_, n := utf8.DecodeLastRuneInString(query)
			query = query[:len(query)-n]
			dirty = true
		case 3, 27:
			e.input.alt = false
			return query, false, nil
		case 13, 10, 9:
			if len(choices) == 0 {
				continue
			}
			choice := choices[selected]
			if strings.HasSuffix(choice, string(filepath.Separator)) {
				query = choice
				dirty = true
				continue
			}
			return choice, true, nil
		}
	}
}
