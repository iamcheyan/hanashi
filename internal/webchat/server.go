package webchat

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/images"
	"github.com/iamcheyan/hoshi/internal/store"
)

const maxUpload = 16 << 20

type Server struct {
	History                      store.Store
	Backend                      chat.Backend
	Model, System                string
	Thinking                     chat.Thinking
	MaxOutput, MaxEdge, MaxBytes int
	locks                        sync.Map
}
type sessionView struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Model string     `json:"model"`
	Turns []turnView `json:"turns,omitempty"`
}
type turnView struct {
	User        string             `json:"user"`
	Assistant   string             `json:"assistant"`
	Timestamp   string             `json:"timestamp"`
	Attachments []store.Attachment `json:"attachments,omitempty"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, page)
	})
	mux.HandleFunc("GET /api/sessions", s.listSessions)
	mux.HandleFunc("POST /api/sessions", s.newSession)
	mux.HandleFunc("GET /api/sessions/{id}", s.getSession)
	mux.HandleFunc("POST /api/sessions/{id}/messages", s.sendMessage)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localRequest(r) {
			http.Error(w, "local requests only", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:")
		mux.ServeHTTP(w, r)
	})
}

func localRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "http" || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.History.List("")
	if err != nil {
		writeError(w, 500, "Could not list conversations")
		return
	}
	out := make([]sessionView, 0, len(sessions))
	for _, item := range sessions {
		out = append(out, sessionView{ID: item.ID, Name: item.Name, Model: item.Model})
	}
	writeJSON(w, out)
}
func (s *Server) newSession(w http.ResponseWriter, r *http.Request) {
	session := s.History.New("New chat", s.Model)
	if err := s.History.State(&session); err != nil {
		writeError(w, 500, "Could not create conversation")
		return
	}
	writeJSON(w, sessionView{ID: session.ID, Name: session.Name, Model: session.Model})
}
func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.History.Load(r.PathValue("id"))
	if err != nil {
		writeError(w, 404, "Conversation not found")
		return
	}
	view := sessionView{ID: session.ID, Name: session.Name, Model: session.Model}
	for _, turn := range session.Turns {
		if turn.Status == "complete" {
			view.Turns = append(view.Turns, turnView{User: turn.User, Assistant: turn.Assistant, Timestamp: turn.Timestamp, Attachments: turn.Attachments})
		}
	}
	writeJSON(w, view)
}
func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeError(w, 400, "Upload is too large or malformed")
		return
	}
	defer r.MultipartForm.RemoveAll()
	original := r.FormValue("message")
	if !utf8.ValidString(original) || len(original) > maxUpload {
		writeError(w, 400, "Message is invalid or too large")
		return
	}
	files := r.MultipartForm.File["files"]
	if len(files) > 10 {
		writeError(w, 400, "Attach at most 10 files")
		return
	}
	var imgs []chat.Image
	var content strings.Builder
	var names []string
	for _, header := range files {
		name := filepath.Base(strings.ReplaceAll(header.Filename, string(rune(92)), "/"))
		if name == "." || name == "" {
			writeError(w, 400, "Invalid file name")
			return
		}
		file, err := header.Open()
		if err != nil {
			writeError(w, 400, "Could not read uploaded file")
			return
		}
		data, readErr := io.ReadAll(io.LimitReader(file, maxUpload+1))
		_ = file.Close()
		if readErr != nil || len(data) > maxUpload {
			writeError(w, 400, "Each file must be 16 MiB or smaller")
			return
		}
		if isImage(name) {
			img, err := decodeImage(name, data, s.MaxEdge, s.MaxBytes)
			if err != nil {
				writeError(w, 400, "Could not decode uploaded image")
				return
			}
			imgs = append(imgs, img)
			names = append(names, name)
			continue
		}
		if !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
			writeError(w, 400, "Files must be UTF-8 text or PNG/JPEG images")
			return
		}
		fmt.Fprintf(&content, "%c<file path=%q>%c%s%c</file>%c", 10, name, 10, string(data), 10, 10)
		names = append(names, name)
	}
	text := original + content.String()
	if strings.TrimSpace(text) == "" && len(imgs) == 0 {
		writeError(w, 400, "Enter a message or attach a file")
		return
	}
	id := r.PathValue("id")
	value, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()
	session, err := s.History.Load(id)
	if err != nil {
		writeError(w, 404, "Conversation not found")
		return
	}
	if session.Model == "" {
		session.Model = s.Model
	}
	var history []chat.Pair
	for _, turn := range session.Turns {
		if turn.Status == "complete" && strings.TrimSpace(turn.User) != "" && strings.TrimSpace(turn.Assistant) != "" {
			history = append(history, chat.Pair{User: turn.User, Assistant: turn.Assistant})
		}
	}
	result := s.Backend.Send(r.Context(), chat.Request{Model: session.Model, Text: text, System: s.System, History: history, Images: imgs, Thinking: s.Thinking, MaxOutput: s.MaxOutput}, nil)
	if result.Err != nil {
		writeError(w, 502, result.Err.Error())
		return
	}
	if session.Name == "New chat" {
		title := strings.Join(strings.Fields(original), " ")
		if title == "" && len(names) > 0 {
			title = names[0]
		}
		if title != "" {
			session.Name = firstRunes(title, 48)
		}
	}
	turn := store.Turn{Model: session.Model, User: text, Assistant: result.Text, Status: "complete", Usage: result.Usage}
	if err := s.History.State(&session); err != nil {
		writeError(w, http.StatusInternalServerError, "Could not update conversation")
		return
	}
	if err := s.History.SaveTurn(&session, turn, imgs); err != nil {
		writeError(w, 500, "Could not save conversation")
		return
	}
	writeJSON(w, map[string]string{"user": text, "assistant": result.Text})
}
func isImage(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".png" || ext == ".jpg" || ext == ".jpeg"
}
func decodeImage(name string, data []byte, edge, limit int) (chat.Image, error) {
	if edge <= 0 {
		edge = 1568
	}
	if limit <= 0 {
		limit = 1_500_000
	}
	file, err := os.CreateTemp("", "hoshi-upload-*")
	if err != nil {
		return chat.Image{}, err
	}
	path := file.Name()
	defer os.Remove(path)
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return chat.Image{}, err
	}
	if closeErr != nil {
		return chat.Image{}, closeErr
	}
	imagePath := path + filepath.Ext(name)
	if err := os.Rename(path, imagePath); err != nil {
		return chat.Image{}, err
	}
	defer os.Remove(imagePath)
	return images.Read(imagePath, edge, limit)
}
func firstRunes(value string, count int) string {
	runes := []rune(strings.Join(strings.Fields(value), " "))
	if len(runes) > count {
		return string(runes[:count])
	}
	return string(runes)
}
func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}
