package webchat

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
)

type backendFunc func(context.Context, chat.Request, func(string)) chat.Result

func (f backendFunc) Send(ctx context.Context, req chat.Request, onText func(string)) chat.Result {
	return f(ctx, req, onText)
}

func TestWebChatStoresNoToolsAndSendsUploadedTextAndImage(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	var received chat.Request
	backend := backendFunc(func(_ context.Context, req chat.Request, _ func(string)) chat.Result {
		received = req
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
