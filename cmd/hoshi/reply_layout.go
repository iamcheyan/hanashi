package main

import (
	"html"
	"strconv"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/terminal"
	"github.com/iamcheyan/hoshi/internal/theme"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	ext "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// The block layout follows Pi's terminal Markdown component.
type replyMarkdown struct {
	width  int
	parser goldmark.Markdown
}

func newReplyRenderer(width int) *replyMarkdown {
	return &replyMarkdown{width: width, parser: goldmark.New(goldmark.WithExtensions(extension.GFM))}
}

type markdownLayout struct {
	source    []byte
	color     bool
	highlight bool
}

// Markdown colors come from the active theme so the whole interface can change
// palette together; the layout code only reads them through these helpers.
func mdMuted() string   { return theme.Current().MarkdownMuted }
func mdMarker() string  { return theme.Current().MarkdownMarker }
func mdHeading() string { return theme.Current().MarkdownHeading }
func mdLink() string    { return theme.Current().MarkdownLink }
func mdCode() string    { return theme.Current().MarkdownCode }
func mdString() string  { return theme.Current().MarkdownString }

func (r *replyMarkdown) render(source string, width int, color bool) string {
	return r.renderWithOptions(source, width, color, true, terminal.ChatIndent)
}

func (r *replyMarkdown) renderPreview(source string, width int, color bool) string {
	return r.renderWithOptions(source, width, color, false, terminal.ChatIndent)
}

// RenderNoIndent renders without the default ChatIndent prefix. Callers that
// supply their own prefix (e.g. assistantMarker) use this to avoid double-indent.
func (r *replyMarkdown) RenderNoIndent(source string, width int, color bool) string {
	return r.renderWithOptions(source, width, color, true, "")
}

func (r *replyMarkdown) RenderPreviewNoIndent(source string, width int, color bool) string {
	return r.renderWithOptions(source, width, color, false, "")
}

func (r *replyMarkdown) renderWithOptions(source string, width int, color, highlight bool, indent string) string {
	layout := markdownLayout{source: []byte(strings.ReplaceAll(source, "\t", "   ")), color: color, highlight: highlight}
	doc := r.parser.Parser().Parse(text.NewReader(layout.source))
	if width < len(indent)+2 {
		indent = ""
	}
	rows := layout.blocks(doc, max(1, width-len(indent)-1), 0)
	if len(rows) == 0 {
		return ""
	}
	if indent != "" {
		for i, row := range rows {
			if strings.TrimSpace(ansi.Strip(row)) != "" {
				rows[i] = indent + row
			} else {
				rows[i] = ""
			}
		}
	}
	return strings.Join(rows, "\n") + "\n"
}

func (m markdownLayout) style(s, codes string) string {
	if !m.color || codes == "" || s == "" {
		return s
	}
	return "\x1b[" + codes + "m" + s + "\x1b[0m"
}

func combineStyle(base, extra string) string {
	if base == "" {
		return extra
	}
	return base + ";" + extra
}

func (m markdownLayout) inline(parent ast.Node, style string) string {
	var out strings.Builder
	for node := parent.FirstChild(); node != nil; node = node.NextSibling() {
		switch n := node.(type) {
		case *ast.Text:
			value := n.Segment.Value(m.source)
			if !n.IsRaw() {
				value = util.UnescapePunctuations(value)
				value = []byte(html.UnescapeString(string(value)))
			}
			out.WriteString(m.style(clean(string(value)), style))
			if n.HardLineBreak() || n.SoftLineBreak() {
				out.WriteByte('\n')
			}
		case *ast.String:
			out.WriteString(m.style(clean(string(n.Value)), style))
		case *ast.CodeSpan:
			var code strings.Builder
			for child := n.FirstChild(); child != nil; child = child.NextSibling() {
				code.WriteString(strings.ReplaceAll(string(child.Text(m.source)), "\n", " "))
			}
			out.WriteString(m.style(code.String(), combineStyle(style, mdMarker())))
		case *ast.Emphasis:
			code := "3"
			if n.Level == 2 {
				code = "1"
			}
			out.WriteString(m.inline(n, combineStyle(style, code)))
		case *ext.Strikethrough:
			out.WriteString(m.inline(n, combineStyle(style, "9")))
		case *ast.Link:
			label := m.inline(n, combineStyle(style, mdLink()+";4"))
			out.WriteString(label)
			url := clean(string(n.Destination))
			if visible := ansi.Strip(label); visible != url && visible != strings.TrimPrefix(url, "mailto:") {
				out.WriteString(m.style(" ("+url+")", mdMuted()))
			}
		case *ast.AutoLink:
			out.WriteString(m.style(clean(string(n.Label(m.source))), combineStyle(style, mdLink()+";4")))
		case *ast.RawHTML:
			for _, segment := range n.Segments.Sliced(0, n.Segments.Len()) {
				raw := string(segment.Value(m.source))
				if !strings.HasPrefix(raw, "<!--") {
					out.WriteString(m.style(clean(raw), style))
				}
			}
		case *ext.TaskCheckBox:
			// The marker belongs to the list prefix so wrapped lines align with the text.
		default:
			out.WriteString(m.inline(n, style))
		}
	}
	return out.String()
}

type markdownUnit struct {
	text  string
	width int
	space bool
}

// Pi wraps CJK graphemes individually and keeps Latin words together.
func markdownUnits(line string) []markdownUnit {
	var units []markdownUnit
	var pending string
	join := false
	for line != "" {
		if line[0] == '\x1b' {
			if end := strings.IndexByte(line, 'm'); end >= 0 {
				pending += line[:end+1]
				line = line[end+1:]
				continue
			}
		}
		cluster, rest, width, _ := uniseg.FirstGraphemeClusterInString(line, -1)
		line = rest
		space := cluster == " "
		cjk := strings.ContainsAny(cluster, "，．：；！？（）［］｛｝“”‘’…—、。") || strings.ContainsFunc(cluster, func(r rune) bool {
			return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo)
		})
		value := pending + cluster
		pending = ""
		if join && !cjk && units[len(units)-1].space == space {
			last := &units[len(units)-1]
			last.text += value
			last.width += width
		} else {
			units = append(units, markdownUnit{value, width, space})
		}
		join = !cjk
	}
	if len(units) > 0 {
		units[len(units)-1].text += pending
	}
	return units
}

func wrapMarkdown(s string, width int) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if ansi.StringWidth(line) <= width {
			out = append(out, line)
			continue
		}
		var row strings.Builder
		length := 0
		active := ""
		flush := func() {
			value := strings.TrimRight(row.String(), " ")
			if active != "" {
				value += "\x1b[0m"
			}
			out = append(out, value)
			row.Reset()
			row.WriteString(active)
			length = 0
		}
		for _, unit := range markdownUnits(line) {
			if length > 0 && length+unit.width > width {
				flush()
				if unit.space {
					unit.text = strings.Join(sgr.FindAllString(unit.text, -1), "")
					unit.width = 0
				}
			}
			for _, code := range sgr.FindAllString(unit.text, -1) {
				if code == "\x1b[0m" {
					active = ""
				} else {
					active += code
				}
			}
			if unit.width > width {
				parts := strings.Split(ansi.Hardwrap(unit.text, width, true), "\n")
				for _, part := range parts[:len(parts)-1] {
					row.WriteString(part)
					flush()
				}
				unit.text = parts[len(parts)-1]
				unit.width = ansi.StringWidth(unit.text)
			}
			row.WriteString(unit.text)
			length += unit.width
		}
		flush()
	}
	return out
}

func (m markdownLayout) blocks(parent ast.Node, width, depth int) []string {
	var rows []string
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		lines := m.block(n, width, depth)
		if len(lines) == 0 {
			continue
		}
		if len(rows) > 0 {
			_, list := n.(*ast.List)
			if n.HasBlankPreviousLines() || !list {
				rows = append(rows, "")
			}
		}
		rows = append(rows, lines...)
	}
	return rows
}

func (m markdownLayout) block(node ast.Node, width, depth int) []string {
	switch n := node.(type) {
	case *ast.Heading:
		style := mdHeading() + ";1"
		prefix := ""
		if n.Level == 1 {
			style += ";4"
		}
		if n.Level >= 3 {
			prefix = strings.Repeat("#", n.Level) + " "
		}
		return wrapMarkdown(m.style(prefix, style)+m.inline(n, style), width)
	case *ast.FencedCodeBlock:
		lang := ""
		if n.Info != nil {
			lang = string(n.Info.Segment.Value(m.source))
		}
		return m.code(n, lang, width)
	case *ast.CodeBlock:
		return m.code(n, "", width)
	case *ast.ThematicBreak:
		return []string{m.style(strings.Repeat("─", min(80, width)), mdMuted())}
	case *ast.Blockquote:
		if width < 3 {
			return m.blocks(n, width, depth)
		}
		rows := m.blocks(n, width-2, 0)
		for i, row := range rows {
			rows[i] = m.style("│ ", mdMuted()) + m.style(strings.ReplaceAll(row, "\x1b[0m", "\x1b[0m\x1b["+mdMuted()+";3m"), mdMuted()+";3")
		}
		return rows
	case *ast.List:
		return m.list(n, width, depth)
	case *ext.Table:
		return m.table(n, width)
	case *ast.HTMLBlock:
		if n.HTMLBlockType == ast.HTMLBlockType2 {
			return nil
		}
		raw := n.Lines().Value(m.source)
		if n.HasClosure() {
			raw = append(append([]byte(nil), raw...), n.ClosureLine.Value(m.source)...)
		}
		return wrapMarkdown(clean(strings.TrimSpace(string(raw))), width)
	default:
		return wrapMarkdown(m.inline(node, ""), width)
	}
}

func (m markdownLayout) code(node ast.Node, lang string, width int) []string {
	source := strings.TrimSuffix(string(node.Lines().Value(m.source)), "\n")
	if _, fenced := node.(*ast.FencedCodeBlock); fenced && node.Lines().Len() > 0 {
		last := node.Lines().At(node.Lines().Len() - 1)
		tail := string(last.Value(m.source))
		if last.Stop == len(m.source) && (tail == "`" || tail == "``" || tail == "~" || tail == "~~") {
			source = strings.TrimSuffix(strings.TrimSuffix(source, tail), "\n")
		}
	}
	code := source
	if m.color {
		code = m.style(source, mdCode())
		language, _, _ := strings.Cut(strings.TrimSpace(lang), " ")
		if m.highlight && language != "" {
			if lexer := lexers.Get(language); lexer != nil {
				if tokens, err := lexer.Tokenise(nil, source); err == nil {
					var highlighted strings.Builder
					for token := tokens(); token != chroma.EOF; token = tokens() {
						style := mdCode()
						switch token.Type.Category() {
						case chroma.Keyword:
							style = mdLink()
						case chroma.Name:
							style = mdHeading()
						case chroma.Comment, chroma.Operator, chroma.Punctuation:
							style = mdMuted()
						case chroma.Literal:
							if token.Type.SubCategory() == chroma.LiteralString {
								style = mdString()
							}
						}
						for i, line := range strings.Split(token.Value, "\n") {
							if i > 0 {
								highlighted.WriteByte('\n')
							}
							highlighted.WriteString(m.style(line, style))
						}
					}
					code = highlighted.String()
				}
			}
		}
	}
	rows := wrapMarkdown(m.style("```"+lang, mdMuted()), width)
	for _, line := range strings.Split(code, "\n") {
		rows = append(rows, wrapMarkdown("  "+line, width)...)
	}
	return append(rows, wrapMarkdown(m.style("```", mdMuted()), width)...)
}

func (m markdownLayout) list(list *ast.List, width, depth int) []string {
	var rows []string
	indent := strings.Repeat(" ", min(4*depth, max(0, width-3)))
	number := list.Start
	for item := list.FirstChild(); item != nil; item = item.NextSibling() {
		marker := "- "
		if list.IsOrdered() {
			marker = strconv.Itoa(number) + ". "
			number++
		}
		if child := item.FirstChild(); child != nil {
			if task, ok := child.FirstChild().(*ext.TaskCheckBox); ok {
				if task.IsChecked {
					marker += "[x] "
				} else {
					marker += "[ ] "
				}
			}
		}
		prefix := indent + m.style(marker, mdMarker())
		continuation := indent + strings.Repeat(" ", len(marker))
		if len(continuation) >= width {
			prefix = ""
			continuation = ""
		}
		itemWidth := width - len(continuation)
		first := true
		for child := item.FirstChild(); child != nil; child = child.NextSibling() {
			if nested, ok := child.(*ast.List); ok {
				rows = append(rows, m.list(nested, width, depth+1)...)
				first = false
				continue
			}
			for _, line := range m.block(child, itemWidth, 0) {
				if first {
					rows = append(rows, prefix+line)
					first = false
				} else {
					rows = append(rows, continuation+line)
				}
			}
		}
		if first {
			rows = append(rows, prefix)
		}
		if !list.IsTight && item.NextSibling() != nil {
			rows = append(rows, "")
		}
	}
	return rows
}

func (m markdownLayout) table(table *ext.Table, width int) []string {
	var rows [][]string
	for row := table.FirstChild(); row != nil; row = row.NextSibling() {
		var cells []string
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			cells = append(cells, m.inline(cell, ""))
		}
		rows = append(rows, cells)
	}
	if len(rows) == 0 || len(rows[0]) == 0 {
		return nil
	}
	columns := len(rows[0])
	available := width - 3*columns - 1
	if available < columns {
		var fallback []string
		for i, row := range rows {
			fallback = append(fallback, wrapMarkdown("| "+strings.Join(row, " | ")+" |", width)...)
			if i == 0 {
				fallback = append(fallback, wrapMarkdown("|"+strings.Repeat(" --- |", columns), width)...)
			}
		}
		return fallback
	}
	natural := make([]int, columns)
	minimum := make([]int, columns)
	for _, row := range rows {
		for i, cell := range row {
			if i >= columns {
				break
			}
			natural[i] = max(natural[i], 1, ansi.StringWidth(cell))
			minimum[i] = max(minimum[i], 1)
			for _, word := range strings.Fields(ansi.Strip(cell)) {
				minimum[i] = max(minimum[i], min(30, ansi.StringWidth(word)))
			}
		}
	}
	widths := make([]int, columns)
	total := 0
	for _, w := range minimum {
		total += w
	}
	if total > available {
		for i, w := range minimum {
			widths[i] = 1 + (w-1)*(available-columns)/(total-columns)
		}
		distributeTableWidth(widths, minimum, available)
	} else {
		capacity := 0
		for i, w := range natural {
			capacity += w - minimum[i]
		}
		for i, w := range minimum {
			widths[i] = w
			if capacity > 0 {
				widths[i] += (natural[i] - w) * min(available-total, capacity) / capacity
			}
		}
		distributeTableWidth(widths, natural, available)
	}
	bars := make([]string, columns)
	for i, w := range widths {
		bars[i] = strings.Repeat("─", w)
	}
	lines := []string{"┌─" + strings.Join(bars, "─┬─") + "─┐"}
	separator := "├─" + strings.Join(bars, "─┼─") + "─┤"
	for i, row := range rows {
		height := 1
		cells := make([][]string, columns)
		for j, w := range widths {
			if j < len(row) {
				cells[j] = wrapMarkdown(row[j], w)
				height = max(height, len(cells[j]))
			}
		}
		for line := 0; line < height; line++ {
			parts := make([]string, columns)
			for j, w := range widths {
				cell := ""
				if line < len(cells[j]) {
					cell = cells[j][line]
				}
				cell += strings.Repeat(" ", max(0, w-ansi.StringWidth(cell)))
				if i == 0 {
					cell = m.style(cell, "1")
				}
				parts[j] = cell
			}
			lines = append(lines, "│ "+strings.Join(parts, " │ ")+" │")
		}
		if i == 0 || i < len(rows)-1 {
			lines = append(lines, separator)
		}
	}
	return append(lines, "└─"+strings.Join(bars, "─┴─")+"─┘")
}

func distributeTableWidth(widths, limits []int, available int) {
	for _, w := range widths {
		available -= w
	}
	for i := range widths {
		if available == 0 {
			break
		}
		if widths[i] < limits[i] {
			widths[i]++
			available--
		}
	}
}
