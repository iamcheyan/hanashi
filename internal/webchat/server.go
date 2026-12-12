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
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/images"
	"github.com/iamcheyan/hoshi/internal/pimsg"
	"github.com/iamcheyan/hoshi/internal/store"
)

const maxUpload = 16 << 20

type Server struct {
	Provider, API                string
	PagePath                     string
	active                       sync.Map
	ASR                          SpeechToText
	TTS                          TextToSpeech
	History                      store.Store
	Backend                      chat.Backend
	LocalModelBackend            chat.Backend
	ListLocalModels              func(context.Context) ([]string, error)
	Model, System                string
	ModelContextWindow           func(string) int
	Language                     string
	Thinking                     chat.Thinking
	PiRunSettings                store.PiRunSettings
	MaxOutput, MaxEdge, MaxBytes int
	locks                        sync.Map
	localModels                  sync.Map
	ListPiSessions               func() []store.Session
	LoadPiSession                func(string) (store.Session, error)
	UpdatePiSessions             func(bool) error
	UpdateWebService             func(bool) error
	PiSessionsEnabled            bool
	PiSessionsSetting            func() (bool, error)
	settingsMu                   sync.RWMutex
	WebAddress                   string
	WebEnabled                   bool
	voiceAudio                   sync.Map
	organizationMu               sync.Mutex
	organization                 sessionOrganization
}
type sessionView struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	Model  string     `json:"model"`
	Pinned bool       `json:"pinned,omitempty"`
	Folder string     `json:"folder,omitempty"`
	Source string     `json:"source,omitempty"`
	Turns  []turnView `json:"turns,omitempty"`
}

type sessionOrganization struct {
	Pinned  map[string]bool   `json:"pinned"`
	Folders map[string]string `json:"folders"`
	Groups  []string          `json:"groups"`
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
		// The page is embedded in the binary. PagePath remains for tests that
		// inject a fixture document.
		document := page
		if s.PagePath != "" {
			data, err := os.ReadFile(s.PagePath)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "Web chat page is unavailable")
				return
			}
			document = string(data)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if s.voiceModeAvailable() {
			w.Header().Set("X-Hoshi-Voice-Available", "true")
		}
		_, _ = io.WriteString(w, document)
	})
	mux.HandleFunc("GET /api/sessions", s.listSessions)
	mux.HandleFunc("PATCH /api/sessions/{id}", s.updateSession)
	mux.HandleFunc("DELETE /api/sessions/{id}", s.deleteSession)
	mux.HandleFunc("GET /api/sessions/{id}/export", s.exportSession)
	mux.HandleFunc("GET /api/folders", s.listFolders)
	mux.HandleFunc("POST /api/folders", s.createFolder)
	mux.HandleFunc("DELETE /api/folders/{name}", s.deleteFolder)
	mux.HandleFunc("POST /api/sessions", s.newSession)
	mux.HandleFunc("POST /api/sessions/{id}/fork", s.forkSession)
	mux.HandleFunc("GET /api/sessions/{id}", s.getSession)
	mux.HandleFunc("POST /api/sessions/{id}/messages", s.sendMessage)
	mux.HandleFunc("DELETE /api/sessions/{id}/generation", s.stopGeneration)
	mux.HandleFunc("POST /api/sessions/{id}/model", s.changeModel)
	mux.HandleFunc("GET /api/models", s.listModels)
	mux.HandleFunc("GET /api/settings", s.settings)
	mux.HandleFunc("PATCH /api/settings", s.updateSettings)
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
	organization := s.loadOrganization()
	sort.SliceStable(sessions, func(i, j int) bool {
		return organization.Pinned[sessions[i].ID] && !organization.Pinned[sessions[j].ID]
	})
	out := make([]sessionView, 0, len(sessions))
	for _, item := range sessions {
		out = append(out, sessionView{ID: item.ID, Name: item.Name, Model: item.Model, Pinned: organization.Pinned[item.ID], Folder: organization.Folders[item.ID]})
	}
	if s.piEnabled() && s.ListPiSessions != nil {
		for _, item := range s.ListPiSessions() {
			out = append(out, sessionView{ID: item.ID, Name: item.Name, Model: item.Model, Source: "pi"})
		}
	}
	writeJSON(w, out)
}

func (s *Server) updateSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.HasPrefix(id, "pi-") {
		writeError(w, http.StatusForbidden, "Pi Agent sessions are read-only")
		return
	}
	var req struct {
		Name   *string `json:"name"`
		Pinned *bool   `json:"pinned"`
		Folder *string `json:"folder"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeError(w, 400, "Invalid session update")
		return
	}
	session, err := s.History.Load(id)
	if err != nil {
		writeError(w, 404, "Conversation not found")
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || len([]rune(name)) > 200 || strings.IndexFunc(name, func(r rune) bool { return r < 32 }) >= 0 {
			writeError(w, 400, "Invalid session name")
			return
		}
		session.Name = name
		if err := s.History.State(&session); err != nil {
			writeError(w, 500, "Could not rename conversation")
			return
		}
	}
	if err := s.updateOrganization(func(o *sessionOrganization) {
		if req.Pinned != nil {
			o.Pinned[id] = *req.Pinned
		}
		if req.Folder != nil {
			folder := strings.TrimSpace(*req.Folder)
			if folder == "" {
				delete(o.Folders, id)
			} else {
				o.Folders[id] = folder
			}
		}
	}); err != nil {
		writeError(w, 500, "Could not save conversation organization")
		return
	}
	organization := s.loadOrganization()
	writeJSON(w, sessionView{ID: session.ID, Name: session.Name, Model: session.Model, Pinned: organization.Pinned[id], Folder: organization.Folders[id]})
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.HasPrefix(id, "pi-") {
		writeError(w, http.StatusForbidden, "Pi Agent sessions are read-only")
		return
	}
	if err := s.History.Delete(id); err != nil {
		writeError(w, 404, "Conversation not found")
		return
	}
	if err := s.updateOrganization(func(o *sessionOrganization) { delete(o.Pinned, id); delete(o.Folders, id) }); err != nil {
		writeError(w, 500, "Could not save conversation organization")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) exportSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.HasPrefix(id, "pi-") && !s.piEnabled() {
		http.NotFound(w, r)
		return
	}
	var session store.Session
	var err error
	if strings.HasPrefix(id, "pi-") && s.LoadPiSession != nil {
		session, err = s.LoadPiSession(strings.TrimPrefix(id, "pi-"))
	} else {
		session, err = s.History.Load(id)
	}
	if err != nil {
		writeError(w, 404, "Conversation not found")
		return
	}
	dir, err := os.MkdirTemp("", "hoshi-session-export-")
	if err != nil {
		writeError(w, 500, "Could not export conversation")
		return
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "export.html")
	if err := s.History.ExportHTML(session, path); err != nil {
		writeError(w, 500, "Could not export conversation")
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		writeError(w, 500, "Could not read export")
		return
	}
	name := strings.NewReplacer("/", "-", "\\", "-", "\"", "").Replace(session.Name)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.html"`)
	_, _ = w.Write(data)
}

func (s *Server) listFolders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.loadOrganization().Groups)
}

func (s *Server) createFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
		writeError(w, 400, "Invalid folder")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len([]rune(name)) > 80 || strings.ContainsAny(name, "\\/\r\n") {
		writeError(w, 400, "Invalid folder name")
		return
	}
	if err := s.updateOrganization(func(o *sessionOrganization) {
		for _, existing := range o.Groups {
			if existing == name {
				return
			}
		}
		o.Groups = append(o.Groups, name)
	}); err != nil {
		writeError(w, 500, "Could not save folder")
		return
	}
	writeJSON(w, map[string]string{"name": name})
}

func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) {
	name, _ := url.PathUnescape(r.PathValue("name"))
	if err := s.updateOrganization(func(o *sessionOrganization) {
		next := o.Groups[:0]
		for _, group := range o.Groups {
			if group != name {
				next = append(next, group)
			}
		}
		o.Groups = next
		for id, folder := range o.Folders {
			if folder == name {
				delete(o.Folders, id)
			}
		}
	}); err != nil {
		writeError(w, 500, "Could not save folder")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) newSession(w http.ResponseWriter, r *http.Request) {
	session := s.History.New("New chat", s.Model)
	if err := s.History.State(&session); err != nil {
		writeError(w, 500, "Could not create conversation")
		return
	}
	if session.Pi != nil {
		if err := session.Pi.SaveEmpty(); err != nil {
			writeError(w, 500, "Could not create conversation")
			return
		}
	}
	writeJSON(w, sessionView{ID: session.ID, Name: session.Name, Model: session.Model})
}
func (s *Server) forkSession(w http.ResponseWriter, r *http.Request) {
	id, external := strings.CutPrefix(r.PathValue("id"), "pi-")
	if !external || !s.piEnabled() || s.LoadPiSession == nil || !s.History.Enabled || s.History.PiDir == "" {
		writeError(w, http.StatusNotFound, "Pi session not found")
		return
	}
	source, err := s.LoadPiSession(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "Pi session not found")
		return
	}
	fork, err := s.History.Fork(source, source.Name+" (fork from Pi)", source.Model)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not fork Pi session")
		return
	}
	writeJSON(w, sessionView{ID: fork.ID, Name: fork.Name, Model: fork.Model})
}

func (s *Server) piEnabled() bool {
	if s.PiSessionsSetting != nil {
		enabled, err := s.PiSessionsSetting()
		return err == nil && enabled
	}
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	return s.PiSessionsEnabled
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.HasPrefix(id, "pi-") && !s.piEnabled() {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(id, "pi-") && s.LoadPiSession != nil {
		session, err := s.LoadPiSession(strings.TrimPrefix(id, "pi-"))
		if err != nil {
			writeError(w, http.StatusNotFound, "Pi session not found")
			return
		}
		view := sessionView{ID: session.ID, Name: session.Name, Model: session.Model, Source: "pi"}
		for _, turn := range session.Turns {
			view.Turns = append(view.Turns, turnView{User: turn.User, Assistant: turn.Assistant, AssistantHTML: renderMarkdown(turn.Assistant), Model: turn.Model, Timestamp: turn.Timestamp})
		}
		writeJSON(w, view)
		return
	}
	session, err := s.History.Load(id)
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
	if strings.HasPrefix(r.PathValue("id"), "pi-") {
		writeError(w, http.StatusForbidden, "Pi sessions are read-only")
		return
	}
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
	if session.Pi != nil && !store.IsHoshiPiSession(session.Pi) {
		writeError(w, 403, "Pi sessions are read-only")
		return
	}
	if session.Model == "" {
		session.Model = s.Model
	}
	backend, request, piConversation := s.conversationRequest(session, text, imgs)
	if piConversation != nil {
		if _, err := piConversation.CompactIfNeeded(ctx, request); err != nil {
			writeError(w, http.StatusBadGateway, "Could not prepare session context")
			return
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
	resetStream := func() error {
		streamMu.Lock()
		defer streamMu.Unlock()
		streamText.Reset()
		if _, err := io.WriteString(w, "event: retry\ndata: {}\n\n"); err != nil {
			streamErr = true
			return err
		}
		flusher.Flush()
		return nil
	}
	persistRetry := request.OnRetry
	request.OnRetry = func(attempt, limit int, delay time.Duration) error {
		if persistRetry != nil {
			if err := persistRetry(attempt, limit, delay); err != nil {
				return err
			}
		}
		return resetStream()
	}
	request.OnContextRetry = resetStream
	result := backend.Send(ctx, request, func(chunk string) {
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
	if session.Pi == nil {
		if err := s.History.SaveTurn(&session, turn, imgs); err != nil {
			data, _ := json.Marshal(map[string]string{"error": "Could not save conversation"})
			_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", data)
			return
		}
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

func (s *Server) conversationRequest(session store.Session, text string, images []chat.Image) (chat.Backend, chat.Request, *store.PiConversation) {
	backend := s.Backend
	provider, api := s.Provider, s.API
	if _, installed := s.localModels.Load(session.Model); s.LocalModelBackend != nil && installed {
		backend, provider, api = s.LocalModelBackend, "openai", "openai-completions"
	}
	settings := store.MergePiRunSettings(s.PiRunSettings, store.LoadPiRunSettings(session.Cwd))
	request := chat.Request{BlockImages: settings.BlockImages(), Model: session.Model, Text: text, System: s.System, Images: images, Thinking: s.Thinking, MaxOutput: s.MaxOutput, Provider: provider, API: api, Retry: chat.DefaultRetryPolicy()}
	var conversation *store.PiConversation
	if session.Pi != nil {
		if store.IsHoshiPiSession(session.Pi) {
			conversation = &store.PiConversation{Session: session.Pi, Backend: backend, Settings: settings}
			if s.ModelContextWindow != nil {
				conversation.Window = s.ModelContextWindow(session.Model)
			}
			conversation.Bind(&request)
			request.BeforeSettle = func(ctx context.Context) error {
				_, err := conversation.CompactIfNeeded(ctx, request)
				return err
			}
		} else {
			request.Context = session.Pi.Project().Messages
			request.ProjectContext = func() []pimsg.Message { return session.Pi.Project().Messages }
		}
	} else {
		for _, turn := range session.Turns {
			if (turn.Status == "complete" || turn.Status == "interrupted") && strings.TrimSpace(turn.User) != "" && strings.TrimSpace(turn.Assistant) != "" {
				request.History = append(request.History, chat.Pair{User: turn.User, Assistant: turn.Assistant})
			}
		}
	}
	return backend, request, conversation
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
	writeJSON(w, map[string]any{"language": s.Language, "model": s.Model, "web_enabled": s.WebEnabled, "web_address": s.WebAddress, "pi_sessions": s.piEnabled()})
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PiSessions *bool `json:"pi_sessions"`
		WebEnabled *bool `json:"web_enabled"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || req.PiSessions == nil && req.WebEnabled == nil {
		writeError(w, 400, "Invalid settings update")
		return
	}
	result := map[string]bool{}
	if req.PiSessions != nil {
		if s.UpdatePiSessions == nil {
			writeError(w, 503, "Pi session setting is read-only")
			return
		}
		if err := s.UpdatePiSessions(*req.PiSessions); err != nil {
			writeError(w, 500, "Could not save settings")
			return
		}
		s.settingsMu.Lock()
		s.PiSessionsEnabled = *req.PiSessions
		s.settingsMu.Unlock()
		result["pi_sessions"] = *req.PiSessions
	}
	if req.WebEnabled != nil {
		if s.UpdateWebService == nil {
			writeError(w, 503, "Web service setting is read-only")
			return
		}
		if err := s.UpdateWebService(*req.WebEnabled); err != nil {
			writeError(w, 500, "Could not save settings")
			return
		}
		s.WebEnabled = *req.WebEnabled
		result["web_enabled"] = *req.WebEnabled
	}
	writeJSON(w, result)
}

func (s *Server) changeModel(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.PathValue("id"), "pi-") {
		writeError(w, http.StatusForbidden, "Pi Agent sessions are read-only")
		return
	}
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
