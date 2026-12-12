package main

import (
	"fmt"
	"strings"

	"github.com/iamcheyan/hoshi/internal/theme"
)

type piEditDiffDetails struct {
	Diff             string `json:"diff"`
	Patch            string `json:"patch"`
	FirstChangedLine *int   `json:"firstChangedLine,omitempty"`
}

type diffRow struct {
	mark     byte
	text     string
	old, new int
}

func editDiff(path, before, after string) piEditDiffDetails {
	oldLines, newLines := patchLines(before), patchLines(after)
	width := len(fmt.Sprint(max(strings.Count(before, "\n"), strings.Count(after, "\n")) + 1))
	// Retain enough context for stable alignment without diffing the entire file.
	const margin = 32
	prefix := 0
	for prefix < min(len(oldLines), len(newLines)) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < min(len(oldLines), len(newLines))-prefix && oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	start, tail := max(0, prefix-margin), max(0, suffix-margin)
	oldLines = oldLines[start : len(oldLines)-tail]
	newLines = newLines[start : len(newLines)-tail]
	if (len(oldLines) + 1) > 400000/(len(newLines)+1) {
		return piEditDiffDetails{Diff: "(diff omitted: file exceeds the Hoshi preview limit)"}
	}
	rows := compareDiffLines(oldLines, newLines)
	for i := range rows {
		rows[i].old += start
		rows[i].new += start
	}
	var display, patch strings.Builder
	fmt.Fprintf(&patch, "--- %s\n+++ %s\n", path, path)
	var first *int
	end := 0
	for i, row := range rows {
		if row.mark == ' ' || i < end {
			continue
		}
		if first == nil {
			line := row.new
			first = &line
		}
		start := max(0, i-4)
		if start > end {
			fmt.Fprintf(&display, " %*s ...\n", width, "")
		}
		end = min(len(rows), i+5)
		for j := i + 1; j < min(len(rows), end+4); j++ {
			if rows[j].mark != ' ' {
				end = min(len(rows), j+5)
			}
		}
		hunk := rows[start:end]
		oldStart, newStart := hunk[0].old, hunk[0].new
		oldCount, newCount := 0, 0
		for _, line := range hunk {
			number := line.old
			if line.mark != '+' {
				oldCount++
			} else {
				number = line.new
			}
			if line.mark != '-' {
				newCount++
			}
			if display.Len() < 16<<10 {
				fmt.Fprintf(&display, "%c%*d %s\n", line.mark, width, number, previewDiffLine(strings.TrimSuffix(line.text, "\n")))
			}
		}
		if oldCount == 0 {
			oldStart--
		}
		if newCount == 0 {
			newStart--
		}
		fmt.Fprintf(&patch, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		for _, line := range hunk {
			fmt.Fprintf(&patch, "%c%s", line.mark, line.text)
			if !strings.HasSuffix(line.text, "\n") {
				patch.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	if (end < len(rows) || tail > 0) && first != nil && display.Len() < 16<<10 {
		fmt.Fprintf(&display, " %*s ...\n", width, "")
	}
	if display.Len() >= 16<<10 {
		display.WriteString("… diff truncated\n")
	}
	patchText := patch.String()
	if len(patchText) > 64<<10 || strings.ContainsAny(path, "\r\n\t") {
		patchText = ""
	}
	return piEditDiffDetails{Diff: strings.TrimSuffix(display.String(), "\n"), Patch: patchText, FirstChangedLine: first}
}

func patchLines(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.SplitAfter(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// fileChangeDiff compares the captured bytes on either side of a write/edit.
// It deliberately does not use git: new files and directories outside a repo
// have exactly the same preview as tracked files.
func fileChangeDiff(before, after string, existed bool) string {
	if existed && before == after {
		return "(no content changes)"
	}
	if len(before)+len(after) > 2<<20 {
		return "(diff omitted: file exceeds 2 MiB)"
	}
	a, b := diffLines(before), diffLines(after)
	if (len(a)+1)*(len(b)+1) > 400000 {
		return fmt.Sprintf("(diff omitted: %d old and %d new lines)", len(a), len(b))
	}
	lines := compareDiffLines(a, b)
	var out strings.Builder
	out.WriteString("--- before\n+++ after\n")
	if !existed {
		out.WriteString("(new file)\n")
	}
	// Emit at most three context lines on each side of changed blocks.
	written := 0
	for k, l := range lines {
		if l.mark == ' ' {
			prev, next := 0, 0
			for p := k - 1; p >= 0 && lines[p].mark == ' '; p-- {
				prev++
			}
			for p := k + 1; p < len(lines) && lines[p].mark == ' '; p++ {
				next++
			}
			if prev >= 3 && next >= 3 {
				continue
			}
		}
		if written >= 120 || out.Len() > 16<<10 {
			out.WriteString("… diff truncated\n")
			break
		}
		text := previewDiffLine(l.text)
		fmt.Fprintf(&out, "%c%s\n", l.mark, text)
		written++
	}
	return out.String()
}

func compareDiffLines(a, b []string) []diffRow {
	// LCS keeps original line order and avoids treating insertions as replacements.
	dp := make([][]int, len(a)+1)
	for i := range dp {
		dp[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	var lines []diffRow
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			lines = append(lines, diffRow{' ', a[i], i + 1, j + 1})
			i++
			j++
		case j < len(b) && (i == len(a) || dp[i][j+1] > dp[i+1][j]):
			lines = append(lines, diffRow{'+', b[j], i + 1, j + 1})
			j++
		default:
			lines = append(lines, diffRow{'-', a[i], i + 1, j + 1})
			i++
		}
	}
	return lines
}

func previewDiffLine(line string) string {
	text := strings.Map(func(r rune) rune {
		if r == '\x1b' || r == '\r' || r == '\x7f' || r == '\u009b' || r < ' ' && r != '\t' {
			return -1
		}
		return r
	}, line)
	if len(text) > 1024 {
		text = text[:1024] + "… [line truncated]"
	}
	return text
}

// styleFileDiff follows Pi's diff palette: additions green, deletions red,
// and context or metadata gray. Colors are limited to this preview block.
func styleFileDiff(diff string, color bool) string {
	lines := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	for i, line := range lines {
		if !color {
			lines[i] = "  " + line
			continue
		}
		pal := theme.Current()
		shade := pal.DiffContext
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			shade = pal.DiffAdded
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			shade = pal.DiffRemoved
		}
		lines[i] = "  \x1b[" + shade + "m" + line + "\x1b[0m"
	}
	return strings.Join(lines, "\n")
}

func diffLines(s string) []string {
	if s == "" {
		return nil
	}
	if strings.HasSuffix(s, "\n") {
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	lines := strings.Split(s, "\n")
	lines[len(lines)-1] += " ⟵ no final newline"
	return lines
}
