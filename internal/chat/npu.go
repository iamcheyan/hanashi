package chat

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed npu_worker.py
var npuWorker string

const NPUProvider = "npu"
const NPUModel = "openvino-npu"

// NPU runs OpenVINO GenAI as a local child process with the NPU device selected.
type NPU struct {
	modelDir, python string
	stream           bool
}

func NewNPU(modelDir, python string, stream bool) *NPU {
	return &NPU{modelDir: modelDir, python: python, stream: stream}
}

func (b *NPU) sendOnce(ctx context.Context, req Request, onText func(string)) Result {
	var reply reply
	fail := func(err error) Result { return reply.result(ctx, "error", err) }
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if err := validateSend(req); err != nil {
		return fail(err)
	}
	var replayErr error
	req, replayErr = withPiContext(req)
	if replayErr != nil {
		return fail(replayErr)
	}
	if len(req.Images) != 0 {
		return fail(errors.New("the Intel NPU backend supports text only"))
	}
	if req.Thinking == ThinkingOn {
		return fail(errors.New("Intel NPU uses the model's reasoning defaults; use /think auto or /think off"))
	}
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		return fail(errors.New("Intel NPU inference requires an x86-64 Linux or Windows host"))
	}
	if info, err := os.Stat(filepath.Join(b.modelDir, "openvino_model.xml")); err != nil || !info.Mode().IsRegular() {
		return fail(errors.New("Intel NPU model directory must contain openvino_model.xml from an OpenVINO GenAI export"))
	}
	messages := make([]map[string]string, 0, len(req.History)*2+2)
	add := func(role, text string) { messages = append(messages, map[string]string{"role": role, "content": text}) }
	if req.System != "" {
		add("system", req.System)
	}
	for _, turn := range req.History {
		add("user", turn.User)
		add("assistant", turn.Assistant)
	}
	add("user", req.Text)
	addPrompts := func(prompts []Prompt) error {
		for _, prompt := range prompts {
			if len(prompt.Images) != 0 {
				return errors.New("the Intel NPU backend supports text only")
			}
			add("user", prompt.Text)
		}
		return nil
	}
	if err := addPrompts(req.InitialSteering); err != nil {
		return fail(err)
	}
	for _, turn := range req.ToolTurns {
		if len(turn.Calls) != 0 {
			return fail(errToolUse)
		}
		add("assistant", turn.Text)
		if err := addPrompts(turn.Following); err != nil {
			return fail(err)
		}
	}
	return b.generate(ctx, messages, req, onText)
}

func (b *NPU) Send(ctx context.Context, req Request, onText func(string)) Result {
	return runToolLoop(ctx, req, onText, b.sendOnce)
}

func (b *NPU) generate(ctx context.Context, messages []map[string]string, req Request, onText func(string)) Result {
	var reply reply
	fail := func(err error) Result { return reply.result(ctx, "error", err) }
	payload, err := json.Marshal(map[string]any{"messages": messages, "max_output": req.MaxOutput, "stream": b.stream})
	if err != nil {
		return fail(err)
	}
	command := exec.CommandContext(ctx, b.python, "-I", "-u", "-c", npuWorker, b.modelDir)
	command.Stdin = bytes.NewReader(payload)
	stdout, err := command.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	if err := command.Start(); err != nil {
		return fail(errors.New("cannot start Python; set npu.python to the environment containing openvino-genai"))
	}
	defer func() { _ = stdout.Close(); _ = command.Process.Kill(); _ = command.Wait() }()
	deliver := onText
	var stripper *thinkStripper
	if req.Thinking == ThinkingOff && onText != nil {
		stripper = newThinkStripper(onText)
		deliver = stripper.Write
	}
	finish := func(stop string, err error) Result {
		if stripper != nil {
			stripper.Flush()
		}
		if req.Thinking == ThinkingOff {
			reply.stripThinking(nil)
		}
		return reply.result(ctx, stop, err)
	}
	reader := &io.LimitedReader{R: stdout, N: maxResponse + 1}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxResponse)
	for scanner.Scan() {
		raw, ok := strings.CutPrefix(scanner.Text(), "hoshi-npu ")
		if !ok {
			continue
		}
		var event npuEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			break
		}
		if event.Error != "" {
			return finish("error", npuError(event.Error))
		}
		reply.append(event.Text, deliver)
		if event.Done {
			total := event.InputTokens + event.OutputTokens
			reply.usage = readUsage(&event.InputTokens, &event.OutputTokens, &total)
			if event.Truncated {
				return finish("max_tokens", nil)
			}
			return finish("end_turn", nil)
		}
	}
	if reader.N == 0 {
		return finish("error", errOALimit)
	}
	return finish("error", errors.New("the Intel NPU worker did not finish; check the OpenVINO GenAI runtime and model"))
}

type npuEvent struct {
	Text         string
	Done         bool
	Error        string
	Truncated    bool
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

func npuError(code string) error {
	switch code {
	case "runtime":
		return errors.New("cannot import OpenVINO GenAI; install openvino-genai in the Python environment configured for Hoshi")
	case "device":
		return errors.New("OpenVINO cannot see an Intel NPU; check the driver and device permissions")
	case "model":
		return errors.New("OpenVINO could not load this model on NPU; use an NPU-compatible OpenVINO GenAI export")
	default:
		return errors.New("Intel NPU generation failed; check model compatibility, chat template, and context length")
	}
}
