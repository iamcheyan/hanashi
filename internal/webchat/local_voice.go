package webchat

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// LocalVoice uses whisper.cpp and Piper binaries with models stored under the
// user's cache directory. It never sends audio or text to a remote service.
type LocalVoice struct {
	WhisperBin, WhisperModel, PiperBin, PiperModel, PiperConfig, FFmpegBin string
}

func NewLocalVoice() *LocalVoice {
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = filepath.Join(os.TempDir(), "hoshi-cache")
	}
	root := filepath.Join(cache, "hoshi", "voice")
	return &LocalVoice{
		WhisperBin:   envOr("HOSHI_WHISPER_BIN", "whisper-cli"),
		WhisperModel: envOr("HOSHI_WHISPER_MODEL", filepath.Join(root, "ggml-small.bin")),
		PiperBin:     envOr("HOSHI_PIPER_BIN", "piper"),
		PiperModel:   envOr("HOSHI_PIPER_MODEL", filepath.Join(root, "zh_CN-huayan-medium.onnx")),
		PiperConfig:  envOr("HOSHI_PIPER_CONFIG", filepath.Join(root, "zh_CN-huayan-medium.onnx.json")),
		FFmpegBin:    envOr("HOSHI_FFMPEG_BIN", "ffmpeg"),
	}
}
func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func downloadModel(ctx context.Context, path, url string) error {
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 20 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download voice model: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download voice model: HTTP %d", resp.StatusCode)
	}
	tmp := path + ".partial"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(tmp)
		return closeErr
	}
	return os.Rename(tmp, path)
}
func (v *LocalVoice) Transcribe(ctx context.Context, audio []byte, _ string) (string, error) {
	if err := downloadModel(ctx, v.WhisperModel, "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.bin"); err != nil {
		return "", err
	}
	input, err := os.CreateTemp("", "hoshi-voice-*.webm")
	if err != nil {
		return "", err
	}
	defer os.Remove(input.Name())
	if _, err = input.Write(audio); err != nil {
		input.Close()
		return "", err
	}
	if err = input.Close(); err != nil {
		return "", err
	}
	wav := input.Name() + ".wav"
	defer os.Remove(wav)
	if out, err := exec.CommandContext(ctx, v.FFmpegBin, "-nostdin", "-v", "error", "-y", "-i", input.Name(), "-ar", "16000", "-ac", "1", wav).CombinedOutput(); err != nil {
		return "", fmt.Errorf("convert recorded audio: %s", strings.TrimSpace(string(out)))
	}
	cmd := exec.CommandContext(ctx, v.WhisperBin, "-m", v.WhisperModel, "-f", wav, "-l", "auto", "-nt", "-np", "-t", "4")
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("whisper.cpp: %s", strings.TrimSpace(diagnostics.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
func (v *LocalVoice) Speak(ctx context.Context, text string) ([]byte, string, error) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return nil, "", fmt.Errorf("empty text")
	}
	if err := downloadModel(ctx, v.PiperModel, "https://huggingface.co/rhasspy/piper-voices/resolve/main/zh/zh_CN/huayan/medium/zh_CN-huayan-medium.onnx"); err != nil {
		return nil, "", err
	}
	if err := downloadModel(ctx, v.PiperConfig, "https://huggingface.co/rhasspy/piper-voices/resolve/main/zh/zh_CN/huayan/medium/zh_CN-huayan-medium.onnx.json"); err != nil {
		return nil, "", err
	}
	f, err := os.CreateTemp("", "hoshi-voice-*.wav")
	if err != nil {
		return nil, "", err
	}
	path := f.Name()
	f.Close()
	defer os.Remove(path)
	cmd := exec.CommandContext(ctx, v.PiperBin, "-m", v.PiperModel, "-c", v.PiperConfig, "-f", path)
	cmd.Stdin = strings.NewReader(text)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, "", fmt.Errorf("piper: %s", strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(path)
	return data, "audio/wav", err
}
