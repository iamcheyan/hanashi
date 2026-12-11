# Voice Mode Design (#218)

## Architecture

```text
Browser Voice Overlay
  ├─ getUserMedia + MediaRecorder + Web Audio RMS endpointing
  ├─ optional interim browser speech captions
  └─ POST audio → localhost Hoshi
       ├─ ffmpeg decode/resample to 16kHz mono
       ├─ whisper.cpp small multilingual model (local ASR)
       ├─ existing chat.Backend.Send (no tools)
       ├─ Piper Huayan medium voice (local TTS)
       └─ ordinary store.SaveTurn → normal chat history
```

Voice assets are downloaded on first use to `~/.cache/hoshi/voice`; no audio or transcript is sent to a hosted speech provider. Executable/model locations can be overridden with `HOSHI_WHISPER_BIN`, `HOSHI_WHISPER_MODEL`, `HOSHI_PIPER_BIN`, `HOSHI_PIPER_MODEL`, `HOSHI_PIPER_CONFIG` and `HOSHI_FFMPEG_BIN`.

## Flow and state

Microphone permission → local spoken greeting → listening → >800 ms RMS silence after detected speech → local transcription → current Hoshi model → persist user/assistant text in session → local speech synthesis → playback/listening loop. During playback, microphone RMS above threshold interrupts playback and starts capture of the interruption. Escape, close and stop release microphone/audio resources.

## Limits

ASR uses whisper.cpp's multilingual small model, not SenseVoice or Faster-Whisper. VAD endpointing is browser RMS-based rather than Silero VAD. TTS uses Piper Huayan, not CosyVoice2/Fish Speech; audio is generated per turn then played, not streamed sentence-by-sentence. Browser interim captions use the optional Web Speech API, whose recognition implementation may be browser/OS dependent. CPU-only HX90 performance is not equivalent to the requested GPU target. The end-to-end HTTP test verifies real local ASR/LLM/TTS, but does not simulate a physical microphone, browser permission dialogs, VAD timing, or barge-in acoustics.

## Files

- `internal/webchat/local_voice.go`: local whisper.cpp/Piper adapters and first-use model downloads.
- `internal/webchat/voice.go`: bounded voice API, session persistence, short-lived audio retrieval.
- `internal/webchat/server.go`: web routes, model/session handlers and voice dependencies.
- `internal/webchat/page.html`: overlay, capture, captions, audio playback, RMS endpointing and barge-in attempt.
- `internal/webchat/voice_test.go`: fake-provider persistence and input validation.
- `voice_mode_test_report.md`: actual checks and known limitations.
