package webchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iamcheyan/hoshi/internal/store"
)

const maxVoiceAudio = 24 << 20

// SpeechToText is the local ASR boundary used by voice sessions.
type SpeechToText interface {
	Transcribe(context.Context, []byte, string) (string, error)
}

// TextToSpeech is the local TTS boundary. Implementations should return audio
// encoded as audio/mpeg, audio/wav, or audio/ogg.
type TextToSpeech interface {
	Speak(context.Context, string) ([]byte, string, error)
}

type voiceExchange struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (s *Server) voiceModeAvailable() bool { return s.ASR != nil && s.TTS != nil }

func (s *Server) voiceGreeting(w http.ResponseWriter, r *http.Request) {
	if !s.voiceModeAvailable() {
		writeError(w, http.StatusNotImplemented, "本机语音识别/合成服务尚未配置")
		return
	}
	const greeting = "你好，我在。今天想聊些什么？"
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	data, mediaType, err := s.TTS.Speak(ctx, greeting)
	if err != nil {
		writeError(w, http.StatusBadGateway, "语音开场生成失败")
		return
	}
	writeAudio(w, data, mediaType)
}

func (s *Server) voiceTurn(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.PathValue("id"), "pi-") {
		writeError(w, http.StatusForbidden, "Pi sessions are read-only")
		return
	}
	if !s.voiceModeAvailable() {
		writeError(w, http.StatusNotImplemented, "本机语音识别/合成服务尚未配置")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxVoiceAudio+4096)
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "音频数据无效或过大")
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, header, err := r.FormFile("audio")
	if err != nil {
		writeError(w, http.StatusBadRequest, "缺少录音音频")
		return
	}
	defer file.Close()
	if header.Size > maxVoiceAudio {
		writeError(w, http.StatusRequestEntityTooLarge, "录音不能超过 24 MiB")
		return
	}
	mime := header.Header.Get("Content-Type")
	if !strings.HasPrefix(mime, "audio/") && mime != "application/octet-stream" {
		writeError(w, http.StatusBadRequest, "仅支持浏览器录制的音频")
		return
	}
	audioData, err := io.ReadAll(io.LimitReader(file, maxVoiceAudio+1))
	if err != nil || len(audioData) == 0 || len(audioData) > maxVoiceAudio {
		writeError(w, http.StatusBadRequest, "录音为空或超过大小限制")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	transcript, err := s.ASR.Transcribe(ctx, audioData, mime)
	if err != nil {
		writeError(w, http.StatusBadGateway, "本地语音识别失败")
		return
	}
	transcript = strings.TrimSpace(transcript)
	if !utf8.ValidString(transcript) || len(transcript) > maxUpload {
		writeError(w, http.StatusBadGateway, "语音识别结果无效")
		return
	}
	if transcript == "" {
		writeError(w, http.StatusUnprocessableEntity, "没有识别到语音内容")
		return
	}
	id := r.PathValue("id")
	lockValue, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	lock := lockValue.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()
	session, err := s.History.Load(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "会话不存在")
		return
	}
	if session.Model == "" {
		session.Model = s.Model
	}
	if session.Pi != nil && !store.IsHoshiPiSession(session.Pi) {
		writeError(w, 403, "Pi sessions are read-only")
		return
	}
	backend, request, piConversation := s.conversationRequest(session, transcript, nil)
	if piConversation != nil {
		if _, err := piConversation.CompactIfNeeded(ctx, request); err != nil {
			writeError(w, http.StatusBadGateway, "Could not prepare session context")
			return
		}
	}
	var answer strings.Builder
	persistRetry := request.OnRetry
	request.OnRetry = func(attempt, limit int, delay time.Duration) error {
		answer.Reset()
		if persistRetry != nil {
			return persistRetry(attempt, limit, delay)
		}
		return nil
	}
	request.OnContextRetry = func() error {
		answer.Reset()
		return nil
	}
	result := backend.Send(ctx, request, func(chunk string) { answer.WriteString(chunk) })
	if result.Err != nil {
		writeError(w, http.StatusBadGateway, "本地对话模型请求失败")
		return
	}
	if result.Text == "" {
		result.Text = answer.String()
	}
	if result.Text == "" || !utf8.ValidString(result.Text) {
		writeError(w, http.StatusBadGateway, "模型回复无效")
		return
	}
	if session.Name == "New chat" {
		session.Name = firstRunes(transcript, 48)
		if err := s.History.State(&session); err != nil {
			writeError(w, http.StatusInternalServerError, "语音会话名称保存失败")
			return
		}
	}
	turn := store.Turn{Model: session.Model, User: transcript, Assistant: result.Text, Usage: result.Usage, Status: "complete"}
	if session.Pi == nil {
		if err := s.History.SaveTurn(&session, turn, nil); err != nil {
			writeError(w, http.StatusInternalServerError, "语音对话保存失败")
			return
		}
	}
	speech, mediaType, err := s.TTS.Speak(ctx, result.Text)
	if err != nil {
		writeError(w, http.StatusBadGateway, "回复语音合成失败")
		return
	}
	key := fmt.Sprintf("%s-%d", session.ID, time.Now().UnixNano())
	s.voiceAudio.Store(key, audioAsset{data: speech, mediaType: mediaType})
	time.AfterFunc(10*time.Minute, func() { s.voiceAudio.Delete(key) })
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"transcript": transcript, "assistant": result.Text, "audio": "/api/voice/audio/" + key, "media_type": mediaType})
}

type audioAsset struct {
	data      []byte
	mediaType string
}

func (s *Server) voiceAudioFile(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	asset, ok := s.voiceAudio.Load(key)
	if !ok {
		http.NotFound(w, r)
		return
	}
	value := asset.(audioAsset)
	writeAudio(w, value.data, value.mediaType)
}

func writeAudio(w http.ResponseWriter, data []byte, mediaType string) {
	if len(data) == 0 || len(data) > maxVoiceAudio || !validAudioType(mediaType) {
		writeError(w, http.StatusBadGateway, "语音合成返回了无效音频")
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	_, _ = io.Copy(w, bytes.NewReader(data))
}

func validAudioType(value string) bool {
	return value == "audio/mpeg" || value == "audio/wav" || value == "audio/ogg" || value == "audio/webm"
}

var errVoiceUnavailable = errors.New("local voice provider unavailable")
