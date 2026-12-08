package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/iamcheyan/hanashi/internal/images"
	"github.com/iamcheyan/hanashi/internal/terminal"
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
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png":
		if a.textOnly() {
			return part, a.imageBlocked()
		}
		img, err := images.Read(name, a.cfg.MaxEdge, a.cfg.MaxBytes)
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
