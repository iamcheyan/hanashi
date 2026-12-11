# Voice Mode Test Report (#218)

## Automated verification

| Test | Result |
|---|---|
| `go test ./...` | Passed |
| `go test -race ./internal/webchat` | Passed |
| Embedded browser JavaScript `node --check` | Passed |
| `git diff --check` | Passed |
| Fake ASR/TTS API test: transcribed text and reply appear in normal history | Passed |
| Local engine end-to-end: Piper-generated Chinese audio → whisper.cpp → local Ollama Qwen → Piper WAV | Passed (HTTP 200) |

The real-model smoke test generated Chinese speech with Piper, uploaded the WAV to a running Hoshi web server, transcribed `请帮我总结。` with whisper.cpp, sent it to local Ollama `qwen3:4b-instruct`, synthesized the response, fetched the short-lived WAV endpoint (HTTP 200), and verified the transcript/reply in ordinary session history. The ASR ran with whisper.cpp's CPU backend on HX90; timings were not retained as a benchmark and no latency target is claimed.

## Not physically/browser validated

- Permission allow/deny and no-device scenarios in a real browser.
- Device removal/reconnection and prolonged recording.
- VAD's exact 800 ms behavior against diverse voices/noise.
- Barge-in behavior against speaker echo and actual user speech.
- Long speech and long-answer performance/latency.

## Known deviations from issue acceptance

- ASR is whisper.cpp small rather than SenseVoice/Faster-Whisper; TTS is Piper Huayan rather than CosyVoice2/Fish Speech.
- VAD is browser RMS thresholding, not Silero VAD.
- Speech processing and TTS are turn-based, not streaming; captions may use browser-dependent SpeechRecognition.
- No trustworthy end-to-end latency benchmark has been collected. The target hardware/GPU acceleration is not present on HX90.

Do not mark the issue's strict acceptance checklist complete until browser/hardware checks and the specified preferred engines/performance are addressed.
