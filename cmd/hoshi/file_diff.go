package main

import (
	"fmt"
	"strings"
)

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
	if len(a)*len(b) > 400000 {
		return fmt.Sprintf("(diff omitted: %d old and %d new lines)", len(a), len(b))
	}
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
	type line struct {
		mark     byte
		text     string
		old, new int
	}
	var lines []line
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			lines = append(lines, line{' ', a[i], i + 1, j + 1})
			i++
			j++
		case j < len(b) && (i == len(a) || dp[i][j+1] >= dp[i+1][j]):
			lines = append(lines, line{'+', b[j], i + 1, j + 1})
			j++
		default:
			lines = append(lines, line{'-', a[i], i + 1, j + 1})
			i++
		}
	}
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
		text := strings.Map(func(r rune) rune {
			if r == '\x1b' || r == '\r' || r == '\x7f' || r == '\u009b' || r < ' ' && r != '\t' {
				return -1
			}
			return r
		}, l.text)
		if len(text) > 1024 {
			text = text[:1024] + "… [line truncated]"
		}
		fmt.Fprintf(&out, "%c%s\n", l.mark, text)
		written++
	}
	return out.String()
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
		shade := "90"
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			shade = "32"
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			shade = "31"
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
