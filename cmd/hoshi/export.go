package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (a *app) exportSession(args []string) (string, error) {
	if len(args) != 0 {
		path := expandPath(args[0])
		if strings.EqualFold(filepath.Ext(path), ".md") {
			return path, a.history.Export(a.session, path)
		}
		return path, a.history.ExportHTML(a.session, path)
	}
	basename := fmt.Sprintf("hoshi-%s-%s", a.session.ID[:min(len(a.session.ID), 12)], time.Now().Format("20060102-150405"))
	for attempt := 0; attempt < 100; attempt++ {
		name := basename
		if attempt > 0 {
			name += fmt.Sprintf("-%d", attempt+1)
		}
		path := name + ".html"
		err := a.history.ExportHTML(a.session, path)
		if !errors.Is(err, os.ErrExist) {
			return path, err
		}
	}
	return "", errors.New("too many exports with the same timestamp")
}
