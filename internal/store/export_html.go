package store

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

//go:embed session.html
var sessionHTML string
var sessionTemplate = template.Must(template.New("session").Parse(sessionHTML))

type exportTurn struct {
	Turn
	Number int
	Answer template.HTML
	Images []template.URL
}

func (s Store) ExportHTML(session Session, path string) error {
	if session.Pi == nil {
		if err := validateSession(&session); err != nil {
			return err
		}
	}
	dir, err := openDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer dir.Close()
	turns := make([]exportTurn, len(session.Turns))
	renderer := goldmark.New(goldmark.WithExtensions(extension.GFM))
	for i, turn := range session.Turns {
		var answer bytes.Buffer
		if err := renderer.Convert([]byte(turn.Assistant), &answer); err != nil {
			return err
		}
		// Goldmark's safe renderer escapes raw HTML and blocks unsafe URL schemes.
		turns[i] = exportTurn{Turn: turn, Number: i + 1, Answer: template.HTML(answer.String()), Images: make([]template.URL, len(turn.Attachments))}
	}
	if session.Pi == nil {
		s.exportImages(session.ID, turns)
	}
	var out bytes.Buffer
	payload := struct {
		Session
		Transcript []exportTurn
	}{session, turns}
	if err := sessionTemplate.Execute(&out, payload); err != nil {
		return err
	}
	return writeExclusive(dir, filepath.Base(path), out.Bytes())
}

func (s Store) exportImages(id string, turns []exportTurn) {
	root, err := s.openRoot(false)
	if err != nil {
		return
	}
	defer root.Close()
	_ = withSession(root, id, false, false, func(dir *os.File) error {
		attachments, err := childDirectory(dir, "attachments", false)
		if err != nil {
			return err
		}
		defer attachments.Close()
		remaining := int64(32 << 20)
		for _, turn := range turns {
			for i, attachment := range turn.Attachments {
				if remaining == 0 || !attachmentRE.MatchString(attachment.File) {
					continue
				}
				data, err := readSmallFile(attachments, strings.TrimPrefix(attachment.File, "attachments/"), min(remaining, 4<<20))
				if err != nil {
					continue
				}
				mime := http.DetectContentType(data)
				switch mime {
				case "image/png", "image/jpeg", "image/gif", "image/webp":
					remaining -= int64(len(data))
					turn.Images[i] = template.URL("data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data))
				}
			}
		}
		return nil
	})
}
