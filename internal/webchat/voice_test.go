package webchat

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
)

type fakeASR struct {
	text string
	err  error
}

func (f fakeASR) Transcribe(context.Context, []byte, string) (string, error) { return f.text, f.err }

type fakeTTS struct{ err error }

func (f fakeTTS) Speak(context.Context, string) ([]byte, string, error) {
	if f.err != nil {
		return nil, "", f.err
	}
	return []byte("RIFFfake"), "audio/wav", nil
}

func TestVoiceTurnWritesRecognizedExchangeToNormalHistory(t *testing.T) {
	history := store.Store{Root: t.TempDir(), Enabled: true}
	backend := backendFunc(func(_ context.Context, req chat.Request, onText func(string)) chat.Result {
		if req.Text != "请帮我总结" || len(req.Tools) != 0 {
			t.Errorf("unexpected chat request: %+v", req)
		}
		onText("这是语音回答")
		return chat.Result{Text: "这是语音回答", Usage: &chat.Usage{InputTokens: 7, OutputTokens: 5}}
	})
	s := &Server{History: history, Backend: backend, Model: "local:test", ASR: fakeASR{text: "请帮我总结"}, TTS: fakeTTS{}}
	created := httptest.NewRecorder()
	s.Handler().ServeHTTP(created, httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/sessions", nil))
	var session sessionView
	if err := json.Unmarshal(created.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	body := new(bytes.Buffer)
	form := multipart.NewWriter(body)
	part, err := form.CreateFormFile("audio", "clip.webm")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("fake audio"))
	_ = form.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+session.ID+"/voice", body)
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", form.FormDataContentType())
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("voice turn returned %d: %s", response.Code, response.Body.String())
	}
	var result struct {
		Transcript string `json:"transcript"`
		Assistant  string `json:"assistant"`
		Audio      string `json:"audio"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Transcript != "请帮我总结" || result.Assistant != "这是语音回答" || !strings.HasPrefix(result.Audio, "/api/voice/audio/") {
		t.Fatalf("unexpected voice result: %+v", result)
	}
	loaded, err := history.Load(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Turns) != 1 || loaded.Turns[0].User != "请帮我总结" || loaded.Turns[0].Assistant != "这是语音回答" {
		t.Fatalf("voice exchange missing from normal history: %+v", loaded.Turns)
	}
}

func TestVoiceEndpointsReportUnavailableProvidersAndRejectBadAudio(t *testing.T) {
	s := &Server{History: store.Store{Root: t.TempDir(), Enabled: true}}
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/voice/greeting", nil))
	if recorder.Code != http.StatusNotImplemented {
		t.Fatalf("greeting status %d", recorder.Code)
	}
	s.ASR = fakeASR{text: "ok"}
	s.TTS = fakeTTS{}
	body := new(bytes.Buffer)
	form := multipart.NewWriter(body)
	_, _ = form.CreateFormField("noise")
	_ = form.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/00000000000000000000000000000000/voice", body)
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", form.FormDataContentType())
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("missing audio status %d: %s", response.Code, response.Body.String())
	}
}
