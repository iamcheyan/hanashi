package terminal

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/iamcheyan/hoshi/internal/theme"
	"github.com/rivo/uniseg"
)

// Footer is the two-line status pinned under the editor.
// Token fields follow pi's footer: cumulative uncached input, output, cache
// read, cache write, the latest cache-hit rate, cost, and context used over
// the context window. Zero token counters are omitted. A nil ContextPercent
// renders as "?".
type Footer struct {
	Path, Provider, Model, Thinking string
	Input, Output                   int
	CacheRead, CacheWrite           int
	CacheHit                        *float64
	Cost                            *float64
	ContextPercent                  *float64
	ContextWindow                   int
	Auto                            bool
	Color                           bool
	ToolsOff                        bool
	Style                           string
	StatusRight                     string
}

// FormatTokens prints compact counts the same way pi's formatTokens does.
func FormatTokens(count int) string {
	if count < 0 {
		count = 0
	}
	switch {
	case count < 1000:
		return strconv.Itoa(count)
	case count < 10000:
		return strconv.FormatFloat(float64(count)/1000, 'f', 1, 64) + "k"
	case count < 1_000_000:
		return strconv.Itoa(int(math.Round(float64(count)/1000))) + "k"
	case count < 10_000_000:
		return strconv.FormatFloat(float64(count)/1_000_000, 'f', 1, 64) + "M"
	default:
		return strconv.Itoa(int(math.Round(float64(count)/1_000_000))) + "M"
	}
}

// RenderFooter returns the path line and the stats line, each fitting width.
func RenderFooter(f Footer, width int) []string {
	if width < 1 {
		return nil
	}
	path := truncatePlain(f.Path, width)
	if f.Color {
		path = dimText(path)
	}
	return []string{path, RenderStatusBar(f, width)}
}

// RenderStatusBar returns the single pinned bottom line with context/usage on
// the left and provider/model/mode on the right.
func RenderStatusBar(f Footer, width int) string {
	if width < 1 {
		return ""
	}
	left, percentAt := footerStats(f)
	right := f.StatusRight
	if right == "" {
		right = f.Model
	}
	if right == "" {
		right = "no-model"
	}
	if f.StatusRight == "" && f.Style != "chat-only" && f.Thinking != "" {
		if f.Thinking == "off" {
			right += " • thinking off"
		} else {
			right += " • " + f.Thinking
		}
	}
	if f.StatusRight == "" && f.ToolsOff {
		right += " • no-tools"
	}
	if f.StatusRight == "" && (f.Style == "brief" || f.Style == "detailed") {
		right += " • " + f.Style
	}
	if f.StatusRight == "" && f.Provider != "" {
		withProvider := "(" + f.Provider + ") " + right
		if visibleWidth(left)+2+visibleWidth(withProvider) <= width {
			right = withProvider
		}
	}
	line := placeFooter(left, right, width)
	if f.Color {
		line = colorizeStats(line, left, percentAt, f)
		if pal := theme.Current(); pal.FooterBG != "" {
			line = paintFooterBar(line, width, pal)
		}
	}
	return line
}

// RenderHeader formats a single top line with title on the left and context
// info (such as directory, branch, and session) right-aligned on the right.
func RenderHeader(title, right string, width int, color bool) string {
	if width < 1 {
		return ""
	}
	left := truncatePlain(title, width)
	leftWidth := visibleWidth(left)
	const gap = 2
	room := width - leftWidth - gap
	var rightText string
	if room > 0 && right != "" {
		rightText = truncatePlain(right, room)
	}
	pad := 0
	if rightText != "" {
		pad = max(gap, width-leftWidth-visibleWidth(rightText))
	}
	if color {
		styledLeft := "\x1b[" + theme.Current().Accent + "m" + left + "\x1b[0m"
		if rightText == "" {
			return styledLeft
		}
		return styledLeft + strings.Repeat(" ", pad) + dimText(rightText)
	}
	if rightText == "" {
		return left
	}
	return left + strings.Repeat(" ", pad) + rightText
}

func footerStats(f Footer) (string, int) {
	var parts []string
	if f.Input != 0 {
		parts = append(parts, "↑"+FormatTokens(f.Input))
	}
	if f.Output != 0 {
		parts = append(parts, "↓"+FormatTokens(f.Output))
	}
	if f.CacheRead != 0 {
		parts = append(parts, "R"+FormatTokens(f.CacheRead))
	}
	if f.CacheWrite != 0 {
		parts = append(parts, "W"+FormatTokens(f.CacheWrite))
	}
	if (f.CacheRead > 0 || f.CacheWrite > 0) && f.CacheHit != nil {
		parts = append(parts, fmt.Sprintf("CH%.1f%%", *f.CacheHit))
	}
	if f.Cost != nil {
		parts = append(parts, fmt.Sprintf("$%.3f", *f.Cost))
	}
	auto := ""
	if f.Auto {
		auto = " (auto)"
	}
	chip := "?/" + FormatTokens(f.ContextWindow) + auto
	if f.ContextPercent != nil {
		chip = fmt.Sprintf("%.1f%%/%s%s", *f.ContextPercent, FormatTokens(f.ContextWindow), auto)
	}
	parts = append(parts, chip)
	left := strings.Join(parts, " ")
	return left, strings.LastIndex(left, chip)
}

func placeFooter(left, right string, width int) string {
	if visibleWidth(left) > width {
		return truncatePlain(left, width)
	}
	const gap = 2
	room := width - visibleWidth(left) - gap
	if room <= 0 {
		return left
	}
	if visibleWidth(right) > room {
		right = truncatePlain(right, room)
	}
	pad := width - visibleWidth(left) - visibleWidth(right)
	if pad < gap {
		pad = gap
	}
	return left + strings.Repeat(" ", pad) + right
}

func colorizeStats(line, left string, percentAt int, f Footer) string {
	if percentAt < 0 || percentAt > len(left) {
		return dimText(line)
	}
	chip := left[percentAt:]
	head := left[:percentAt]
	tail := ""
	if len(line) >= len(left) {
		tail = line[len(left):]
	}
	colored := chip
	if f.ContextPercent != nil {
		switch {
		case *f.ContextPercent > 90:
			colored = "\x1b[" + theme.Current().Error + "m" + chip + "\x1b[39m"
		case *f.ContextPercent > 70:
			colored = "\x1b[" + theme.Current().Warning + "m" + chip + "\x1b[39m"
		}
	}
	return dimText(head) + colored + dimText(tail)
}

// paintFooterBar fills the whole status row with the theme's bar colors so the
// pinned line reads as terminal chrome rather than transcript text.
func paintFooterBar(line string, width int, pal theme.Theme) string {
	if pad := width - visibleWidth(line); pad > 0 {
		line += strings.Repeat(" ", pad)
	}
	base := "\x1b[" + pal.FooterFG + "m\x1b[" + pal.FooterBG + "m"
	if pal.FooterFG == "" {
		base = "\x1b[" + pal.FooterBG + "m"
	}
	// Re-apply the bar foreground after every inner reset so chips keep the
	// bar's text color while the background stays filled.
	if pal.FooterFG != "" {
		line = strings.ReplaceAll(line, "\x1b[39m", "\x1b[39m\x1b["+pal.FooterFG+"m")
	}
	return base + line + "\x1b[0m"
}

func dimText(s string) string {
	if s == "" {
		return ""
	}
	return "\x1b[" + theme.Current().Muted + "m" + s + "\x1b[39m"
}

func visibleWidth(s string) int {
	w := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		w += g.Width()
	}
	return w
}

func truncatePlain(s string, width int) string {
	if width <= 0 || s == "" {
		return ""
	}
	if visibleWidth(s) <= width {
		return s
	}
	ellipsis := "..."
	if visibleWidth(ellipsis) >= width {
		return strings.Repeat(".", width)
	}
	limit := width - visibleWidth(ellipsis)
	var b strings.Builder
	used := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		if used+g.Width() > limit {
			break
		}
		b.WriteString(g.Str())
		used += g.Width()
	}
	b.WriteString(ellipsis)
	return b.String()
}
