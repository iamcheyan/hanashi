package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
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

func findWithRipgrep(ctx context.Context, root, absDir string, matchGlob func(string) bool, limit, maxChars int) (string, bool) {
	rg := ripgrepPath()
	if rg == "" {
		return "", false
	}
	cmd := exec.CommandContext(ctx, rg,
		"--files",
		"--hidden",
		"--no-require-git",
		"--color=never",
		"--glob", "!.git",
		"--glob", "!.git/**",
	)
	cmd.Dir = absDir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false
	}
	if err := cmd.Start(); err != nil {
		return "", false
	}

	var matches []string
	truncated := false
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		relBaseSlash := filepath.ToSlash(strings.TrimPrefix(scanner.Text(), "./"))
		if relBaseSlash == "" {
			continue
		}
		absPath := filepath.Join(absDir, filepath.FromSlash(relBaseSlash))
		relRoot, err := filepath.Rel(root, absPath)
		if err != nil {
			continue
		}
		relRootSlash := filepath.ToSlash(relRoot)
		if hasDeniedSegment(relRootSlash) {
			continue
		}
		if matchGlob(relBaseSlash) || matchGlob(relRootSlash) {
			matches = append(matches, relRootSlash)
			if len(matches) >= limit {
				truncated = true
				break
			}
		}
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return "", false
	}
	if !truncated && waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 1 {
			return "", false
		}
	}
	if len(matches) == 0 {
		return "No files found matching pattern.\n", true
	}
	sort.Strings(matches)
	var out strings.Builder
	shown := 0
	for _, m := range matches {
		line := m + "\n"
		if out.Len()+len(line) > maxChars {
			truncated = true
			break
		}
		out.WriteString(line)
		shown++
	}
	if truncated {
		fmt.Fprintf(&out, "[truncated at %d results; narrow pattern or path]\n", shown)
	}
	return out.String(), true
}

func grepWithRipgrep(ctx context.Context, root, absTarget, relTarget string, isDir bool, args grepArgs, limit, maxChars, maxLineChars int) (string, bool) {
	rg := ripgrepPath()
	if rg == "" {
		return "", false
	}
	rgArgs := []string{
		"--no-heading",
		"--with-filename",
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
		rgArgs = append(rgArgs, "--glob", g)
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
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false
	}
	if err := cmd.Start(); err != nil {
		return "", false
	}

	var out strings.Builder
	matchCount := 0
	truncated := false
	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		rawLine, readErr := reader.ReadString('\n')
		if len(rawLine) > 0 {
			line := strings.TrimRight(rawLine, "\r\n")
			filePart, rest, ok := strings.Cut(line, ":")
			if ok {
				numPart, textPart, ok2 := strings.Cut(rest, ":")
				if ok2 {
					relRootSlash := relTarget
					if isDir {
						cleanFile := strings.TrimPrefix(filepath.ToSlash(filePart), "./")
						absFile := filepath.Join(absTarget, filepath.FromSlash(cleanFile))
						if rel, err := filepath.Rel(root, absFile); err == nil {
							relRootSlash = filepath.ToSlash(rel)
						}
					}
					if !hasDeniedSegment(relRootSlash) {
						formatted := fmt.Sprintf("%s:%s:%s\n", relRootSlash, numPart, truncateRunes(textPart, maxLineChars))
						if out.Len()+len(formatted) > maxChars {
							truncated = true
							break
						}
						out.WriteString(formatted)
						matchCount++
						if matchCount >= limit {
							truncated = true
							break
						}
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return "", false
	}
	if !truncated && waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 1 {
			return "", false
		}
	}
	if matchCount == 0 {
		return "No matches found.\n", true
	}
	if truncated {
		fmt.Fprintf(&out, "[truncated at %d matches; narrow path, glob, or pattern]\n", matchCount)
	}
	return out.String(), true
}
