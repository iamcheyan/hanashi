package webchat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/pimsg"
	"github.com/iamcheyan/hoshi/internal/store"
)

type backendFunc func(context.Context, chat.Request, func(string)) chat.Result

func (f backendFunc) Send(ctx context.Context, req chat.Request, onText func(string)) chat.Result {
	return f(ctx, req, onText)
}

func TestWebChatStoresNoToolsAndSendsUploadedTextAndImage(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	var received chat.Request
	backend := backendFunc(func(_ context.Context, req chat.Request, onText func(string)) chat.Result {
		received = req
		onText("Reply from test backend")
		return chat.Result{Text: "Reply from test backend", StopReason: "end_turn"}
	})
	handler := (&Server{History: history, Backend: backend, Model: "test-model"}).Handler()
	create := httptest.NewRecorder()
	createRequest := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/sessions", nil)
	handler.ServeHTTP(create, createRequest)
	if create.Code != http.StatusOK {
		t.Fatalf("create status %d: %s", create.Code, create.Body.String())
	}
	var session sessionView
	if err := json.Unmarshal(create.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	imageData := new(bytes.Buffer)
	pic := image.NewRGBA(image.Rect(0, 0, 2, 2))
	pic.Set(0, 0, color.White)
	if err := png.Encode(imageData, pic); err != nil {
		t.Fatal(err)
	}
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	_ = writer.WriteField("message", "Review these attachments")
	file, err := writer.CreateFormFile("files", "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("plain uploaded text"))
	imageFile, err := writer.CreateFormFile("files", "pixel.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = imageFile.Write(imageData.Bytes())
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+session.ID+"/messages", body)
	request.Host = "127.0.0.1"
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("send status %d: %s", response.Code, response.Body.String())
	}
	if len(received.Tools) != 0 || received.ToolHandler != nil || received.ToolRichHandler != nil {
		t.Fatalf("web request enabled tools: %+v", received)
	}
	if len(received.Images) != 1 || !strings.Contains(received.Text, "plain uploaded text") || !strings.Contains(received.Text, "Review these attachments") {
		t.Fatalf("uploaded inputs missing: text=%q images=%d", received.Text, len(received.Images))
	}
	loaded, err := history.Load(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Turns) != 1 || loaded.Turns[0].Assistant != "Reply from test backend" || len(loaded.Turns[0].Attachments) != 1 {
		t.Fatalf("conversation was not persisted: %+v", loaded)
	}
	if loaded.Name != "Review these attachments" {
		t.Fatalf("conversation title = %q", loaded.Name)
	}
}

func TestWebChatUsesInstalledLocalModelAndLanguageSetting(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	var routedToLocal bool
	remote := backendFunc(func(_ context.Context, _ chat.Request, _ func(string)) chat.Result {
		return chat.Result{Text: "remote", StopReason: "end_turn"}
	})
	local := backendFunc(func(_ context.Context, req chat.Request, onText func(string)) chat.Result {
		routedToLocal = req.Model == "llama3:latest" && len(req.Tools) == 0
		onText("local reply")
		return chat.Result{Text: "local reply", StopReason: "end_turn"}
	})
	server := &Server{History: history, Backend: remote, LocalModelBackend: local, Model: "remote-model", Language: "ja", ListLocalModels: func(context.Context) ([]string, error) { return []string{"llama3:latest"}, nil }}
	handler := server.Handler()
	settings := httptest.NewRecorder()
	handler.ServeHTTP(settings, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/settings", nil))
	if !strings.Contains(settings.Body.String(), `"language":"ja"`) {
		t.Fatalf("unexpected settings: %s", settings.Body.String())
	}
	models := httptest.NewRecorder()
	handler.ServeHTTP(models, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/models", nil))
	if !strings.Contains(models.Body.String(), "llama3:latest") {
		t.Fatalf("installed model missing: %s", models.Body.String())
	}
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/sessions", nil))
	var session sessionView
	if err := json.Unmarshal(created.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	selectBody := strings.NewReader(`{"model":"llama3:latest"}`)
	selected := httptest.NewRecorder()
	selectRequest := httptest.NewRequest(http.MethodPost, "/api/sessions/"+session.ID+"/model", selectBody)
	selectRequest.Host = "127.0.0.1"
	selectRequest.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(selected, selectRequest)
	if selected.Code != http.StatusOK {
		t.Fatalf("model selection failed: %d %s", selected.Code, selected.Body.String())
	}
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	_ = writer.WriteField("message", "hi")
	_ = writer.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+session.ID+"/messages", body)
	request.Host = "127.0.0.1"
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !routedToLocal {
		t.Fatalf("model did not route to installed local backend: code=%d local=%t", response.Code, routedToLocal)
	}
}

func TestWebChatStopGenerationPersistsPartialTurn(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	started := make(chan struct{})
	backend := backendFunc(func(ctx context.Context, _ chat.Request, onText func(string)) chat.Result {
		onText("partial answer")
		close(started)
		<-ctx.Done()
		return chat.Result{Text: "partial answer", StopReason: "interrupted", Err: ctx.Err()}
	})
	server := &Server{History: history, Backend: backend, Model: "test-model"}
	handler := server.Handler()
	create := httptest.NewRecorder()
	handler.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/sessions", nil))
	var session sessionView
	if err := json.Unmarshal(create.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	_ = writer.WriteField("message", "keep writing")
	_ = writer.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+session.ID+"/messages", body)
	request.Host = "127.0.0.1"
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { handler.ServeHTTP(response, request); close(done) }()
	<-started
	stop := httptest.NewRecorder()
	handler.ServeHTTP(stop, httptest.NewRequest(http.MethodDelete, "http://127.0.0.1/api/sessions/"+session.ID+"/generation", nil))
	<-done
	if !strings.Contains(response.Body.String(), "event: stopped") {
		t.Fatalf("stop event missing: %s", response.Body.String())
	}
	loaded, err := history.Load(session.ID)
	if err != nil || len(loaded.Turns) != 1 || loaded.Turns[0].Status != "interrupted" || loaded.Turns[0].Assistant != "partial answer" {
		t.Fatalf("partial turn not persisted: turns=%+v err=%v", loaded.Turns, err)
	}
}

func TestWebSessionManagementRenamePinFolderExportAndDelete(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	server := &Server{History: history, Model: "test-model"}
	handler := server.Handler()
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/sessions", nil))
	var session sessionView
	if err := json.Unmarshal(created.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	folder := httptest.NewRecorder()
	folderReq := httptest.NewRequest(http.MethodPost, "/api/folders", strings.NewReader(`{"name":"Research"}`))
	folderReq.Host = "127.0.0.1"
	folderReq.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(folder, folderReq)
	if folder.Code != http.StatusOK {
		t.Fatalf("create folder: %d %s", folder.Code, folder.Body.String())
	}
	update := httptest.NewRecorder()
	updateReq := httptest.NewRequest(http.MethodPatch, "/api/sessions/"+session.ID, strings.NewReader(`{"name":"Pinned chat","pinned":true,"folder":"Research"}`))
	updateReq.Host = "127.0.0.1"
	updateReq.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(update, updateReq)
	if update.Code != http.StatusOK || !strings.Contains(update.Body.String(), `"pinned":true`) || !strings.Contains(update.Body.String(), `"folder":"Research"`) {
		t.Fatalf("update session: %d %s", update.Code, update.Body.String())
	}
	export := httptest.NewRecorder()
	handler.ServeHTTP(export, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sessions/"+session.ID+"/export", nil))
	if export.Code != http.StatusOK || !strings.Contains(export.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(export.Body.String(), "Pinned chat") {
		t.Fatalf("export: %d %s", export.Code, export.Body.String())
	}
	deleted := httptest.NewRecorder()
	delReq := httptest.NewRequest(http.MethodDelete, "/api/sessions/"+session.ID, nil)
	delReq.Host = "127.0.0.1"
	handler.ServeHTTP(deleted, delReq)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", deleted.Code)
	}
	if _, err := history.Load(session.ID); err == nil {
		t.Fatal("session still exists")
	}
}

func TestPiSessionsReadOnlyAndDisabled(t *testing.T) {
	server := &Server{History: store.Store{Root: t.TempDir(), Enabled: true}, LoadPiSession: func(string) (store.Session, error) { return store.Session{ID: "pi-test", Name: "pi"}, nil }}
	h := server.Handler()
	for _, tc := range []struct {
		method, path string
		want         int
	}{{"GET", "/api/sessions/pi-test", 404}, {"POST", "/api/sessions/pi-test/messages", 403}, {"POST", "/api/sessions/pi-test/voice", 403}, {"PATCH", "/api/sessions/pi-test", 403}, {"DELETE", "/api/sessions/pi-test", 403}} {
		r := httptest.NewRequest(tc.method, "http://127.0.0.1"+tc.path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
}

func TestWebChatServesConfiguredPage(t *testing.T) {
	pagePath := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(pagePath, []byte("test page"), 0600); err != nil {
		t.Fatal(err)
	}
	handler := (&Server{PagePath: pagePath}).Handler()
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "test page" || response.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("configured page response: status=%d type=%q body=%q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

func TestWebChatReportsUnavailablePage(t *testing.T) {
	handler := (&Server{PagePath: filepath.Join(t.TempDir(), "missing.html")}).Handler()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "Web chat page is unavailable") {
		t.Fatalf("missing page response: status=%d body=%q", response.Code, response.Body.String())
	}
}

// The chat page is bundled, so a default build serves it without any plugin.
func TestWebChatServesEmbeddedPageByDefault(t *testing.T) {
	handler := (&Server{}).Handler()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "<html") {
		t.Fatalf("embedded page response: status=%d body=%q", response.Code, response.Body.String()[:min(80, response.Body.Len())])
	}
}

func TestWebChatRejectsNonLocalHost(t *testing.T) {
	handler := (&Server{}).Handler()
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	request.Host = "example.com"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("status %d, expected forbidden", response.Code)
	}
}

func TestWebChatStreamsGeneratedTextAndRendersMarkdown(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	backend := backendFunc(func(_ context.Context, _ chat.Request, onText func(string)) chat.Result {
		onText("**first**")
		onText("\n\n- second")
		return chat.Result{Text: "**first**\n\n- second", StopReason: "end_turn", Usage: &chat.Usage{InputTokens: 3, OutputTokens: 4}}
	})
	handler := (&Server{History: history, Backend: backend, Model: "test-model"}).Handler()
	create := httptest.NewRecorder()
	handler.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/sessions", nil))
	var session sessionView
	if err := json.Unmarshal(create.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	_ = writer.WriteField("message", "stream this")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+session.ID+"/messages", body)
	request.Host = "127.0.0.1"
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "event: delta") || !strings.Contains(response.Body.String(), "event: done") || !strings.Contains(response.Body.String(), `"html":"\u003cp\u003e\u003cstrong\u003efirst\u003c/strong`) {
		t.Fatalf("unexpected stream %d %q", response.Code, response.Body.String())
	}
	loaded, err := history.Load(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Turns) != 1 || !strings.Contains(renderMarkdown(loaded.Turns[0].Assistant), "<strong>first</strong>") {
		t.Fatalf("markdown was not retained/renderable: %+v", loaded.Turns)
	}
}

func TestPiWebContextOverflowRecovery(t *testing.T) {
	for _, overflowAgain := range []bool{false, true} {
		t.Run(fmt.Sprintf("second-overflow-%t", overflowAgain), func(t *testing.T) {
			const old = "old context marker"
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				payload := string(body)
				if n := calls.Add(1); n == 1 || n == 3 && overflowAgain {
					if n == 1 && !strings.Contains(payload, old) {
						t.Error("initial request lost old context")
					}
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, "{\"error\":{\"code\":\"context_length_exceeded\"}}")
					return
				} else if n == 2 {
					if !strings.Contains(payload, "context summarization assistant") || !strings.Contains(payload, old) {
						t.Error("missing summary request or old context")
					}
					fmt.Fprint(w, "{\"choices\":[{\"message\":{\"content\":\"checkpoint marker\"},\"finish_reason\":\"stop\"}]}")
					return
				} else if n != 3 || strings.Contains(payload, old) || !strings.Contains(payload, "checkpoint marker") || strings.Count(payload, "new prompt") != 1 {
					t.Error("retry did not use the compacted projection and exactly one user prompt")
				}
				fmt.Fprint(w, "{\"choices\":[{\"message\":{\"content\":\"recovered\"},\"finish_reason\":\"stop\"}]}")
			}))
			defer provider.Close()
			history := store.Store{Root: t.TempDir(), PiDir: t.TempDir(), Enabled: true}
			session := history.New("Test", "fixture")
			for _, message := range []pimsg.Message{
				chat.PiUserMessage(chat.Prompt{Text: old}),
				{Role: pimsg.RoleAssistant, Content: chat.PiUserMessage(chat.Prompt{Text: "old answer"}).Content, StopReason: pimsg.StopStop},
				chat.PiUserMessage(chat.Prompt{Text: strings.Repeat("x", 80000)}),
				{Role: pimsg.RoleAssistant, Content: chat.PiUserMessage(chat.Prompt{Text: "recent answer"}).Content, StopReason: pimsg.StopStop},
			} {
				if _, err := session.Pi.AppendMessage(message); err != nil {
					t.Fatal(err)
				}
			}
			backend := chat.NewOpenAI(provider.URL+"/v1/chat/completions", false)
			handler := (&Server{History: history, Backend: backend, Provider: "openai", API: "openai-completions", Model: "fixture"}).Handler()
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			if err := form.WriteField("message", "new prompt"); err != nil {
				t.Fatal(err)
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "http://localhost/api/sessions/"+session.ID+"/messages", &body)
			req.Header.Set("Content-Type", form.FormDataContentType())
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			output := rec.Body.String()
			if rec.Code != http.StatusOK || calls.Load() != 3 || !strings.Contains(output, "event: retry") || strings.Contains(output, "event: error") != overflowAgain || strings.Contains(output, "event: done") == overflowAgain {
				t.Fatalf("status = %d, requests = %d, output = %s", rec.Code, calls.Load(), output)
			}
			loaded, err := history.Load(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			counts := map[string]int{}
			for _, entry := range loaded.Pi.ActiveBranch() {
				counts[entry.Type]++
			}
			if counts["compaction"] != 1 || counts["context_edit"] != 1 {
				t.Fatalf("unexpected persisted entries: %v", counts)
			}
		})
	}
}
