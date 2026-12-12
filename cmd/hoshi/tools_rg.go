package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

var ripgrepPath = sync.OnceValue(func() string {
	path, err := exec.LookPath("rg")
	if err != nil {
		return ""
	}
	return path
})

// findWithFD uses the same native glob engine as Pi when fd is installed.
func findWithFD(ctx context.Context, root, dir, pattern string, limit, maxBytes int, allowOutside bool) (string, bool) {
	fd, err := exec.LookPath("fd")
	if err != nil {
		return "", false
	}
	if runtime.GOOS == "windows" {
		pattern = strings.ReplaceAll(pattern, "\\", "/")
	}
	for strings.HasPrefix(pattern, "./") {
		pattern = pattern[2:]
	}
	args := []string{"--color=never", "--hidden", "--print0", "--exclude", ".git"}
	insideRepo := false
	for path := dir; ; path = filepath.Dir(path) {
		if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
			insideRepo = true
			break
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	if !insideRepo {
		args = append(args, "--no-require-git")
	}
	var matchPath func(string) bool
	absolutePattern := filepath.IsAbs(pattern)
	if runtime.GOOS == "windows" && strings.Contains(pattern, "/") {
		// Enumerate with fd because Windows versions disagree on full-path globs.
		matchPath, err = compileFindGlob(pattern)
		if err != nil {
			return "", false
		}
		pattern = ""
	} else {
		args = append(args, "--glob")
		if pattern == strings.ToLower(pattern) {
			args = append(args, "--ignore-case")
		}
	}
	if matchPath == nil && strings.Contains(pattern, "/") {
		args = append(args, "--full-path")
		if !absolutePattern {
			escape := strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]", "{", "\\{", "}", "\\}")
			pattern = escape.Replace(strings.TrimRight(filepath.ToSlash(dir), "/")) + "/" + pattern
		}
	}
	cmd := exec.CommandContext(ctx, fd, append(args, "--", pattern, dir)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return "", false
	}
	var matches []string
	scanner := bufio.NewScanner(stdout)
	scanner.Split(splitNullPath)
	for scanner.Scan() {
		path := filepath.Clean(scanner.Text())
		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." || !pathInside(dir, path) || !symlinkAllowed(root, path, allowOutside) {
			continue
		}
		result := filepath.ToSlash(rel)
		if matchPath != nil {
			candidate := result
			if absolutePattern {
				candidate = filepath.ToSlash(path)
			}
			if !matchPath(candidate) {
				continue
			}
		}
		if strings.HasSuffix(filepath.ToSlash(scanner.Text()), "/") {
			result += "/"
		}
		matches = append(matches, result)
		if len(matches) > limit {
			_ = cmd.Process.Kill()
			break
		}
	}
	if scanner.Err() != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil || scanner.Err() != nil || waitErr != nil && len(matches) <= limit {
		return "", false
	}
	var notices []string
	if len(matches) > limit {
		matches = matches[:limit]
		notices = append(notices, fmt.Sprintf("%d results limit reached. Use limit=%d for more, or refine pattern", limit, limit*2))
	}
	if len(matches) == 0 {
		return "No files found matching pattern", true
	}
	return formatPiToolLines(matches, notices, maxBytes), true
}

func splitNullPath(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if end := bytes.IndexByte(data, 0); end >= 0 {
		return end + 1, data[:end], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func grepWithRipgrep(ctx context.Context, absTarget string, isDir bool, args grepArgs, limit, maxChars, maxLineChars int) (string, bool, error) {
	rg := ripgrepPath()
	if rg == "" {
		return "", false, nil
	}
	rgArgs := []string{
		"--json",
		"--no-config",
		"--line-number",
		"--color=never",
		"--hidden",
		"--no-require-git",
		"--max-filesize", strconv.Itoa(grepMaxFileBytes),
		"--glob", "!.git",
		"--glob", "!.git/**",
	}
	if args.IgnoreCase || args.IgnoreCaseCamel {
		rgArgs = append(rgArgs, "--ignore-case")
	}
	if args.Literal {
		rgArgs = append(rgArgs, "--fixed-strings")
	}
	if g := strings.TrimSpace(args.Glob); g != "" {
		prefix := ""
		if strings.HasPrefix(g, "!") {
			prefix, g = "!", g[1:]
		}
		for strings.HasPrefix(g, "./") {
			g = g[2:]
		}
		rgArgs = append(rgArgs, "--glob", prefix+g)
	}
	contextLines := grepContextLines(args.Context)
	if contextLines > 0 {
		rgArgs = append(rgArgs, "--context", strconv.Itoa(contextLines))
	}
	rgArgs = append(rgArgs, "--", args.Pattern)
	cmdDir := absTarget
	if !isDir {
		cmdDir = filepath.Dir(absTarget)
		rgArgs = append(rgArgs, filepath.Base(absTarget))
	} else {
		rgArgs = append(rgArgs, ".")
	}

	cmd := exec.CommandContext(ctx, rg, rgArgs...)
	cmd.Dir = cmdDir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, nil
	}
	if err := cmd.Start(); err != nil {
		return "", false, nil
	}

	var rows []string
	var lastFile string
	matchCount, trailingEnd, outputBytes := 0, 0, 0
	moreMatches, stopped, linesTruncated := false, false, false
	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		raw, readErr := reader.ReadBytes('\n')
		var event struct {
			Type string
			Data struct {
				Path, Lines ripgrepText
				Number      int `json:"line_number"`
			}
		}
		if json.Unmarshal(raw, &event) == nil && (event.Type == "match" || event.Type == "context") {
			file := event.Data.Path.decode()
			number := event.Data.Number
			isMatch := event.Type == "match"
			inWindow := file == lastFile && number <= trailingEnd
			if matchCount < limit || inWindow {
				name := filepath.Base(file)
				if isDir {
					name = strings.TrimPrefix(filepath.ToSlash(file), "./")
				}
				sep := "-"
				if isMatch && matchCount < limit {
					sep = ":"
				}
				line := strings.TrimSuffix(strings.TrimSuffix(event.Data.Lines.decode(), "\n"), "\r")
				short := truncateGrepLine(line, maxLineChars)
				linesTruncated = linesTruncated || short != line
				if outputBytes-1 <= maxChars {
					row := fmt.Sprintf("%s%s%d%s %s", name, sep, number, sep, short)
					rows = append(rows, row)
					outputBytes += len(row) + 1
				}
			}
			if isMatch && matchCount < limit {
				matchCount++
				lastFile, trailingEnd = file, number+contextLines
			} else if matchCount == limit {
				moreMatches = moreMatches || isMatch
				if moreMatches && !(inWindow && number < trailingEnd) {
					stopped = true
					_ = cmd.Process.Kill()
					break
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return "", true, ctx.Err()
	}
	if !stopped && waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 1 {
			if message := strings.TrimSpace(stderr.String()); message != "" {
				return "", true, fmt.Errorf("ripgrep failed: %s", truncateRunes(clean(message), 1000))
			}
			return "", true, waitErr
		}
	}
	if matchCount == 0 {
		return "No matches found", true, nil
	}
	var notices []string
	if moreMatches {
		notices = append(notices, fmt.Sprintf("%d matches limit reached. Use limit=%d for more, or refine pattern", limit, limit*2))
	}
	return formatGrepRows(rows, notices, maxChars, maxLineChars, linesTruncated), true, nil
}

// Ripgrep encodes invalid UTF-8 as base64 in JSON events.
type ripgrepText struct{ Text, Bytes string }

func (t ripgrepText) decode() string {
	if t.Bytes == "" {
		return t.Text
	}
	data, _ := base64.StdEncoding.DecodeString(t.Bytes)
	return strings.ToValidUTF8(string(data), "�")
}
