package terminal

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// Choice keeps searchable session text out of the rendered label.
type Choice struct {
	Label  string
	Search string
	Sort   string
}

// Select presents a keyboard-driven list using the same input buffer as Read.
// Up/Down or Ctrl-P/Ctrl-N moves (wrapping at ends), typing filters options,
// Backspace edits the filter, Enter accepts, Esc cancels,
// and Ctrl-C/Ctrl-D cancels. The rendered menu is erased cleanly on exit.
func (e *Editor) Select(title string, options []string, initial ...int) (int, error) {
	items := make([]Choice, len(options))
	for i, option := range options {
		items[i] = Choice{Label: option}
	}
	return e.selectItems(title, items, true, false, initial...)
}

// SelectItems searches both visible labels and the additional item text.
func (e *Editor) SelectItems(title string, items []Choice, initial ...int) (int, error) {
	return e.selectItems(title, items, false, false, initial...)
}

// SelectSessions supports recent and alphabetical session ordering.
func (e *Editor) SelectSessions(title string, items []Choice, initial ...int) (int, error) {
	return e.selectItems(title, items, false, true, initial...)
}

func (e *Editor) selectItems(title string, items []Choice, wrap, sortable bool, initial ...int) (int, error) {
	options := make([]string, len(items))
	searchText := make([]string, len(items))
	for i, item := range items {
		options[i] = item.Label
		searchText[i] = item.Label
		if item.Search != "" {
			searchText[i] += " " + item.Search
		}
	}
	in, out := e.in, e.out
	if in == nil {
		return -1, errors.New("interactive selection requires a terminal")
	}
	if len(options) == 0 {
		return -1, errors.New("no choices available")
	}
	fd := int(in.Fd())
	if !term.IsTerminal(fd) {
		return -1, errors.New("interactive selection requires a terminal")
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return -1, err
	}
	defer term.Restore(fd, state)
	e.input.fd = fd
	e.input.alt = false

	initialIdx := 0
	if len(initial) != 0 {
		initialIdx = min(max(initial[0], 0), len(options)-1)
	}
	width, height, err := term.GetSize(fd)
	if err != nil || width < 8 || height < 5 {
		width, height = 80, 24
	}
	availHeight := height
	if e.anchor.active && e.anchor.lines > 0 && availHeight > e.anchor.lines+3 {
		availHeight -= e.anchor.lines
	}
	maxVisible := min(len(options), min(10, max(1, availHeight-3)))

	query := ""
	filter := filterOptionIndices
	if wrap {
		filter = filterLabels
	}
	filtered := filter(searchText, "")
	sortMode := 0
	applySort := func(indices []int) []int {
		result := append([]int(nil), indices...)
		if !sortable || sortMode == 0 {
			return result
		}
		sort.SliceStable(result, func(i, j int) bool {
			left, right := items[result[i]].Sort, items[result[j]].Sort
			if left == "" {
				left = options[result[i]]
			}
			if right == "" {
				right = options[result[j]]
			}
			left, right = strings.ToLower(left), strings.ToLower(right)
			if sortMode == 2 {
				return left > right
			}
			return left < right
		})
		return result
	}
	filtered = applySort(filtered)
	selected := initialIdx
	if sortable {
		selected = 0
		for i, index := range filtered {
			if index == initialIdx {
				selected = i
				break
			}
		}
	}
	start := 0
	renderedLines := 0

	clearMenu := func() {
		if renderedLines <= 0 {
			return
		}
		var b strings.Builder
		for i := 0; i < renderedLines; i++ {
			b.WriteString("\x1b[1A\r\x1b[2K")
		}
		_, _ = io.WriteString(out, b.String())
		renderedLines = 0
	}

	draw := func() error {
		var frame strings.Builder
		if renderedLines > 0 {
			fmt.Fprintf(&frame, "\x1b[%dA", renderedLines)
		}
		header := title
		if sortable {
			header += "  [" + []string{"recent", "name ↑", "name ↓"}[sortMode] + "] Ctrl+S"
		}
		if query != "" {
			header = fmt.Sprintf("%s  /%s (%d/%d)", header, query, len(filtered), len(options))
		} else if len(options) > maxVisible {
			header = fmt.Sprintf("%s  (%d/%d)", header, selected+1, len(options))
		}
		header = truncatePlain(singleLine(header), max(1, width-2))
		if e.Color {
			fmt.Fprintf(&frame, "\r\x1b[2K\x1b[90m%s\x1b[39m\r\n", header)
		} else {
			fmt.Fprintf(&frame, "\r\x1b[2K%s\r\n", header)
		}
		lines := 1

		rowMaxWidth := max(4, width-5)
		if len(filtered) == 0 {
			msg := truncatePlain("(no matches)", rowMaxWidth)
			if e.Color {
				fmt.Fprintf(&frame, "\r\x1b[2K   \x1b[90m%s\x1b[39m\r\n", msg)
			} else {
				fmt.Fprintf(&frame, "\r\x1b[2K   %s\r\n", msg)
			}
			lines++
		} else {
			if selected >= len(filtered) {
				selected = len(filtered) - 1
			}
			if selected < 0 {
				selected = 0
			}
			visible := min(len(filtered), maxVisible)
			start = min(max(start, selected-visible+1), selected)
			if start+visible > len(filtered) {
				start = max(0, len(filtered)-visible)
			}
			for i := start; i < start+visible; i++ {
				raw := singleLine(options[filtered[i]])
				text := ansi.Truncate(raw, rowMaxWidth, "…")
				if i == selected {
					if e.Color {
						fmt.Fprintf(&frame, "\r\x1b[2K\x1b[36m → %s\x1b[39m\r\n", text)
					} else {
						fmt.Fprintf(&frame, "\r\x1b[2K → %s\r\n", text)
					}
				} else {
					if e.Color {
						if head, tail, ok := splitOptionLabel(text); ok {
							fmt.Fprintf(&frame, "\r\x1b[2K   %s\x1b[90m%s\x1b[39m\r\n", head, tail)
						} else {
							fmt.Fprintf(&frame, "\r\x1b[2K   %s\r\n", text)
						}
					} else {
						fmt.Fprintf(&frame, "\r\x1b[2K   %s\r\n", text)
					}
				}
				lines++
			}
		}
		// Erase any leftover rows when filtering shrinks the list.
		extra := renderedLines - lines
		for i := 0; i < extra; i++ {
			frame.WriteString("\r\x1b[2K\r\n")
		}
		if extra > 0 {
			fmt.Fprintf(&frame, "\x1b[%dA", extra)
		}
		renderedLines = lines
		_, err := io.WriteString(out, frame.String())
		return err
	}

	if err := draw(); err != nil {
		return -1, err
	}
	for {
		k, text, err := e.input.next()
		if err != nil {
			clearMenu()
			return -1, err
		}
		switch k {
		case 19: // Ctrl-S, matching Pi's session sort toggle without stealing Tab.
			if !sortable {
				continue
			}
			sortMode = (sortMode + 1) % 3
			filtered = applySort(filter(searchText, query))
			selected = 0
			start = 0
			if err := draw(); err != nil {
				clearMenu()
				return -1, err
			}
		case keyUp, 16:
			if len(filtered) > 0 {
				if selected > 0 {
					selected--
				} else if wrap {
					selected = len(filtered) - 1
				}
			}
			if err := draw(); err != nil {
				clearMenu()
				return -1, err
			}
		case keyDown, 14:
			if len(filtered) > 0 {
				if selected+1 < len(filtered) {
					selected++
				} else if wrap {
					selected = 0
				}
			}
			if err := draw(); err != nil {
				clearMenu()
				return -1, err
			}
		case keyPageUp, keyPageDown:
			step := maxVisible
			if k == keyPageUp {
				step = -step
			}
			selected = min(max(0, selected+step), max(0, len(filtered)-1))
			if err := draw(); err != nil {
				clearMenu()
				return -1, err
			}
		case '\r', '\n':
			if len(filtered) == 0 {
				continue
			}
			choice := filtered[selected]
			clearMenu()
			return choice, nil
		case 0x1b:
			clearMenu()
			return -1, errors.New("selection canceled")
		case 3, 4:
			clearMenu()
			return -1, errors.New("selection canceled")
		case 8, 127:
			if query != "" {
				_, size := utf8.DecodeLastRuneInString(query)
				query = query[:len(query)-size]
				filtered = applySort(filter(searchText, query))
				selected = 0
				start = 0
				if err := draw(); err != nil {
					clearMenu()
					return -1, err
				}
			}
		case keyText, keyPaste:
			if text != "" {
				query += singleLine(text)
				filtered = applySort(filter(searchText, query))
				selected = 0
				start = 0
				if err := draw(); err != nil {
					clearMenu()
					return -1, err
				}
			}
		}
	}
}

func splitOptionLabel(text string) (head, tail string, ok bool) {
	if idx := strings.Index(text, " · "); idx > 0 {
		return text[:idx], text[idx:], true
	}
	if idx := strings.Index(text, "  "); idx > 0 {
		return text[:idx], text[idx:], true
	}
	return "", "", false
}

func filterLabels(options []string, query string) []int {
	tokens := strings.Fields(strings.ToLower(query))
	var matches []int
	for i, option := range options {
		label := strings.ToLower(option)
		matched := true
		for _, token := range tokens {
			if !strings.Contains(label, token) {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, i)
		}
	}
	return matches
}

func filterOptionIndices(options []string, query string) []int {
	query = strings.TrimSpace(query)
	var pattern *regexp.Regexp
	if strings.HasPrefix(query, "re:") {
		var err error
		pattern, err = regexp.Compile("(?i)" + strings.TrimSpace(strings.TrimPrefix(query, "re:")))
		if err != nil || len(strings.TrimSpace(query[3:])) == 0 {
			return nil
		}
	}
	tokens := searchTokens(strings.ToLower(query))
	indices := make([]int, 0, len(options))
	if pattern == nil && len(tokens) == 0 {
		for i := range options {
			indices = append(indices, i)
		}
		return indices
	}
	for i, opt := range options {
		lower := strings.ToLower(opt)
		if pattern != nil {
			if pattern.MatchString(opt) {
				indices = append(indices, i)
			}
			continue
		}
		matched := true
		for _, tok := range tokens {
			if !matchesSearchToken(lower, tok) {
				matched = false
				break
			}
		}
		if matched {
			indices = append(indices, i)
		}
	}
	return indices
}

func searchTokens(query string) []string {
	if strings.Count(query, "\"")%2 != 0 {
		return strings.Fields(query)
	}
	var tokens []string
	for len(query) > 0 {
		query = strings.TrimSpace(query)
		if query == "" {
			break
		}
		if query[0] == '"' {
			end := strings.IndexByte(query[1:], '"') + 2
			tokens = append(tokens, query[:end])
			query = query[end:]
		} else {
			end := strings.IndexAny(query, " \t\n\"")
			if end < 0 {
				end = len(query)
			}
			tokens = append(tokens, query[:end])
			query = query[end:]
		}
	}
	return tokens
}

func matchesSearchToken(text, token string) bool {
	if strings.HasPrefix(token, "\"") && strings.HasSuffix(token, "\"") {
		phrase := strings.Join(strings.Fields(strings.Trim(token, "\"")), " ")
		return strings.Contains(strings.Join(strings.Fields(text), " "), phrase)
	}
	for _, char := range token {
		index := strings.IndexRune(text, char)
		if index < 0 {
			return false
		}
		text = text[index+utf8.RuneLen(char):]
	}
	return true
}
