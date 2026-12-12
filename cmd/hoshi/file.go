package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/images"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func (a *app) readFile(name string) (terminal.Part, error) {
	var part terminal.Part
	info, err := os.Lstat(name)
	if err != nil {
		return part, err
	}
	if !info.Mode().IsRegular() {
		return part, errors.New("select a regular file")
	}
	if images.ImageMIME(name) != "" {
		if a.textOnly() {
			return part, a.imageBlocked()
		}
		img, err := images.ReadWithOptions(name, a.imageResizeOptions())
		if err != nil {
			return part, err
		}
		return terminal.Part{Image: &img}, nil
	}
	const limit = 16 << 20
	if info.Size() > limit {
		return part, errors.New("text file exceeds 16 MiB")
	}
	f, err := os.Open(name)
	if err != nil {
		return part, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return part, err
	}
	if len(data) > limit {
		return part, errors.New("text file exceeds 16 MiB")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return part, errors.New("select a UTF-8 text file or PNG/JPEG image")
	}
	return terminal.Part{File: &terminal.FilePart{Name: name, Text: string(data)}}, nil
}

func (a *app) imageMaxEdge() int {
	edge := a.cfg.MaxEdge
	if edge <= 0 {
		edge = 2000
	}
	return edge
}

func (a *app) imageMaxBytes() int {
	limit := a.cfg.MaxBytes
	if limit <= 0 {
		limit = 3538943
	}
	return limit
}

func (a *app) imageResizeOptions() images.ResizeOptions {
	edge := a.imageMaxEdge()
	options := images.ResizeOptions{MaxWidth: edge, MaxHeight: edge, MaxBytes: a.imageMaxBytes(), JPEGQuality: 80}
	profile, ok := store.LoadPiImageResizeProfile(a.cfg.Provider, a.session.Model)
	if !ok {
		return options
	}
	if profile.MaxWidth != nil {
		options.MaxWidth = min(edge, *profile.MaxWidth)
	}
	if profile.MaxHeight != nil {
		options.MaxHeight = min(edge, *profile.MaxHeight)
	}
	if profile.MaxBytes != nil {
		options.MaxBase64Bytes = *profile.MaxBytes
	}
	if profile.JPEGQuality != nil {
		options.JPEGQuality = *profile.JPEGQuality
	}
	return options
}

// isSlashCommand distinguishes interactive slash commands (/model, /exit, /q)
// from pasted filesystem paths (/tmp/shot.png, /home/user/a.go).
func isSlashCommand(msg string) bool {
	if !strings.HasPrefix(msg, "/") || strings.HasPrefix(msg, "//") || strings.Contains(msg, "\n") {
		return false
	}
	first, _, _ := strings.Cut(msg, " ")
	if len(first) > 1 && strings.Contains(first[1:], "/") {
		return false
	}
	return true
}

// recallPrompt preserves literal slash-prefixed prompts when they are submitted again.
func recallPrompt(text string) string {
	if isSlashCommand(text) || strings.HasPrefix(text, "//") {
		return "/" + text
	}
	return text
}

func isImageExt(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg":
		return true
	default:
		return false
	}
}

// inlineImageRE matches quoted or unquoted local PNG/JPEG path candidates anywhere
// in a message, including immediately after CJK/ASCII punctuation (e.g. "。/tmp/a.png"
// or "图:/tmp/a.png") and paths with shell-escaped spaces (e.g. "/tmp/my\ shot.png").
var inlineImageRE = regexp.MustCompile(`(?i)(?:'([^'\r\n]+\.(?:png|jpe?g))'|"([^"\r\n]+\.(?:png|jpe?g))"|((?:file://|@)?(?:~\/|\/|\.\.?\/|[A-Za-z0-9._-]+(?:\/[A-Za-z0-9._-]+)*)(?:\\ |[^\s'"<>()\[\]{}:，。、：；！？（）【】「」『』,;])*\.(?:png|jpe?g)))`)

func normalizeLocalImagePath(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", false
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return "", false
	}
	if strings.HasPrefix(lower, "file://") {
		u, err := url.Parse(p)
		if err != nil || u.Path == "" {
			return "", false
		}
		unescaped, err := url.PathUnescape(u.Path)
		if err != nil {
			unescaped = u.Path
		}
		p = unescaped
	} else {
		p = strings.TrimPrefix(p, "@")
		p = strings.ReplaceAll(p, `\ `, " ")
	}
	p = expandPath(p)
	if p == "" || !isImageExt(p) {
		return "", false
	}
	return p, true
}

// extractInlineImages finds existing local PNG/JPEG paths in msg (including paths
// outside the current workspace such as /tmp or ~/Desktop), loads them as inline
// chat.Image attachments, and replaces each path with a concise attached-image
// tag so the model sees the image directly without re-reading the path.
func (a *app) extractInlineImages(msg string) (string, []chat.Image, error) {
	matches := inlineImageRE.FindAllStringSubmatchIndex(msg, -1)
	if len(matches) == 0 {
		return msg, nil, nil
	}
	var out strings.Builder
	var attached []chat.Image
	seen := make(map[string]string) // resolved path -> display name
	last := 0

	for _, loc := range matches {
		fullStart, fullEnd := loc[0], loc[1]
		// Skip http:// or https:// URLs whose tail matched the relative-path branch.
		if fullStart >= 3 && strings.HasSuffix(msg[:fullStart], "://") {
			continue
		}
		var raw string
		switch {
		case loc[2] >= 0:
			raw = msg[loc[2]:loc[3]]
		case loc[4] >= 0:
			raw = msg[loc[4]:loc[5]]
		case loc[6] >= 0:
			raw = msg[loc[6]:loc[7]]
		}
		candidate, ok := normalizeLocalImagePath(raw)
		if !ok {
			continue
		}
		absPath, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(absPath)
		if err != nil {
			continue
		}
		if hasDeniedSegment(resolved) {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if name, dup := seen[resolved]; dup {
			out.WriteString(msg[last:fullStart])
			fmt.Fprintf(&out, "[attached image: %s]", name)
			last = fullEnd
			continue
		}
		if a.textOnly() {
			return msg, nil, a.imageBlocked()
		}
		img, err := images.Read(resolved, a.imageMaxEdge(), a.imageMaxBytes())
		if err != nil {
			return msg, nil, fmt.Errorf("%s: %w", filepath.Base(resolved), err)
		}
		seen[resolved] = img.Name
		attached = append(attached, img)
		out.WriteString(msg[last:fullStart])
		fmt.Fprintf(&out, "[attached image: %s]", img.Name)
		last = fullEnd
	}
	if len(attached) == 0 {
		return msg, nil, nil
	}
	out.WriteString(msg[last:])
	return out.String(), attached, nil
}
