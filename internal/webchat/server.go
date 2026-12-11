package webchat

import (
	"context"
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
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/images"
	"github.com/iamcheyan/hoshi/internal/store"
)

const maxUpload = 16 << 20

type Server struct {
	active                       sync.Map
	ASR                          SpeechToText
	TTS                          TextToSpeech
	History                      store.Store
	Backend                      chat.Backend
	LocalModelBackend            chat.Backend
	ListLocalModels              func(context.Context) ([]string, error)
	Model, System                string
	Language                     string
	Thinking                     chat.Thinking
	MaxOutput, MaxEdge, MaxBytes int
	locks                        sync.Map
	localModels                  sync.Map
	voiceAudio                   sync.Map
}
type sessionView struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Model string     `json:"model"`
	Turns []turnView `json:"turns,omitempty"`
}
type turnView struct {
	User          string             `json:"user"`
	Assistant     string             `json:"assistant"`
	AssistantHTML string             `json:"assistant_html"`
	Model         string             `json:"model"`
	Usage         *chat.Usage        `json:"usage,omitempty"`
	Timestamp     string             `json:"timestamp"`
	Attachments   []store.Attachment `json:"attachments,omitempty"`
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
		if s.voiceModeAvailable() {
			w.Header().Set("X-Hoshi-Voice-Available", "true")
		}
		_, _ = io.WriteString(w, page)
	})
	mux.HandleFunc("GET /api/sessions", s.listSessions)
	mux.HandleFunc("POST /api/sessions", s.newSession)
	mux.HandleFunc("GET /api/sessions/{id}", s.getSession)
	mux.HandleFunc("POST /api/sessions/{id}/messages", s.sendMessage)
	mux.HandleFunc("DELETE /api/sessions/{id}/generation", s.stopGeneration)
	mux.HandleFunc("POST /api/sessions/{id}/model", s.changeModel)
	mux.HandleFunc("GET /api/models", s.listModels)
	mux.HandleFunc("GET /api/settings", s.settings)
	mux.HandleFunc("GET /api/voice/greeting", s.voiceGreeting)
	mux.HandleFunc("POST /api/sessions/{id}/voice", s.voiceTurn)
	mux.HandleFunc("GET /api/voice/audio/{key}", s.voiceAudioFile)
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
		if turn.Status == "complete" || turn.Status == "interrupted" {
			view.Turns = append(view.Turns, turnView{User: turn.User, Assistant: turn.Assistant, AssistantHTML: renderMarkdown(turn.Assistant), Model: turn.Model, Usage: turn.Usage, Timestamp: turn.Timestamp, Attachments: turn.Attachments})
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
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s.active.Store(id, cancel)
	defer s.active.Delete(id)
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
		if (turn.Status == "complete" || turn.Status == "interrupted") && strings.TrimSpace(turn.User) != "" && strings.TrimSpace(turn.Assistant) != "" {
			history = append(history, chat.Pair{User: turn.User, Assistant: turn.Assistant})
		}
	}
	backend := s.Backend
	if s.LocalModelBackend != nil {
		if _, installed := s.localModels.Load(session.Model); installed {
			backend = s.LocalModelBackend
		}
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		writeError(w, http.StatusInternalServerError, "Streaming is unavailable")
		return
	}
	_, _ = io.WriteString(w, ": generating\n\n")
	flusher.Flush()
	var streamMu sync.Mutex
	var streamText strings.Builder
	streamErr := false
	result := backend.Send(ctx, chat.Request{Model: session.Model, Text: text, System: s.System, History: history, Images: imgs, Thinking: s.Thinking, MaxOutput: s.MaxOutput}, func(chunk string) {
		streamMu.Lock()
		defer streamMu.Unlock()
		if streamErr {
			return
		}
		streamText.WriteString(chunk)
		data, _ := json.Marshal(map[string]string{"text": chunk, "html": renderMarkdown(streamText.String())})
		if _, err := fmt.Fprintf(w, "event: delta\ndata: %s\n\n", data); err != nil {
			streamErr = true
			return
		}
		flusher.Flush()
	})
	streamMu.Lock()
	writeFailed := streamErr
	streamMu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	if result.Text == "" {
		result.Text = streamText.String()
	}
	if result.Err != nil && ctx.Err() == nil {
		data, _ := json.Marshal(map[string]string{"error": result.Err.Error()})
		_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", data)
		flusher.Flush()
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
	status := "complete"
	if ctx.Err() != nil || result.StopReason == "interrupted" {
		status = "interrupted"
	}
	if status == "interrupted" && strings.TrimSpace(result.Text) == "" {
		_, _ = io.WriteString(w, "event: stopped-before-token\ndata: {}\n\n")
		return
	}
	turn := store.Turn{Model: session.Model, User: text, Assistant: result.Text, Status: status, Usage: result.Usage}
	if err := s.History.State(&session); err != nil {
		data, _ := json.Marshal(map[string]string{"error": "Could not update conversation"})
		_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", data)
		return
	}
	if err := s.History.SaveTurn(&session, turn, imgs); err != nil {
		data, _ := json.Marshal(map[string]string{"error": "Could not save conversation"})
		_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", data)
		return
	}
	if writeFailed {
		return
	}
	if status == "interrupted" {
		_, _ = io.WriteString(w, "event: stopped\ndata: {}\n\n")
		return
	}
	_, _ = io.WriteString(w, "event: done\ndata: {}\n\n")
}

func (s *Server) stopGeneration(w http.ResponseWriter, r *http.Request) {
	if cancel, ok := s.active.Load(r.PathValue("id")); ok {
		cancel.(context.CancelFunc)()
	}
	w.WriteHeader(http.StatusNoContent)
}

func contains(models []string, model string) bool {
	for _, candidate := range models {
		if candidate == model {
			return true
		}
	}
	return false
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	models := []string{}
	if s.ListLocalModels != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		var err error
		models, err = s.ListLocalModels(ctx)
		if err != nil {
			models = []string{}
		} else {
			for _, model := range models {
				s.localModels.Store(model, struct{}{})
			}
		}
	}
	writeJSON(w, map[string]any{"current": s.Model, "installed": models})
}

func (s *Server) settings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]string{"language": s.Language, "model": s.Model})
}

func (s *Server) changeModel(w http.ResponseWriter, r *http.Request) {
	if s.ListLocalModels == nil {
		writeError(w, http.StatusNotFound, "No installed local models are available")
		return
	}
	var request struct {
		Model string `json:"model"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request) != nil {
		writeError(w, http.StatusBadRequest, "Invalid model selection")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	models, err := s.ListLocalModels(ctx)
	if err != nil || !contains(models, request.Model) {
		writeError(w, http.StatusBadRequest, "Choose an installed local model")
		return
	}
	id := r.PathValue("id")
	value, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()
	session, err := s.History.Load(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "Conversation not found")
		return
	}
	session.Model = request.Model
	if err := s.History.State(&session); err != nil {
		writeError(w, http.StatusInternalServerError, "Could not update conversation")
		return
	}
	s.localModels.Store(request.Model, struct{}{})
	writeJSON(w, map[string]string{"model": request.Model})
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
