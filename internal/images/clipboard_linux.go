//go:build linux

package images

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
)

var errClipboardUnavailable = errors.New("no Linux clipboard image reader is available")

func readSystemClipboard(ctx context.Context) ([]byte, error) {
	data, err := readLinuxClipboard(ctx)
	if err == nil {
		return data, nil
	}
	if os.Getenv("WSL_INTEROP") != "" {
		return readWindowsClipboard(ctx)
	}
	if errors.Is(err, errClipboardUnavailable) {
		return nil, errors.New("clipboard image paste requires wl-paste or xclip")
	}
	return nil, err
}

func readLinuxClipboard(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, clipboardTimeout)
	defer cancel()
	commands := []struct {
		name string
		args []string
	}{
		{name: "wl-paste", args: []string{"--no-newline", "--type", "image/png"}},
		{name: "wl-paste", args: []string{"--no-newline", "--type", "image/jpeg"}},
		{name: "xclip", args: []string{"-selection", "clipboard", "-t", "image/png", "-o"}},
		{name: "xclip", args: []string{"-selection", "clipboard", "-t", "image/jpeg", "-o"}},
	}
	commandFound := false
	for _, clipboardCommand := range commands {
		data, err := runClipboardCommand(ctx, clipboardCommand.name, clipboardCommand.args...)
		if err == nil && len(data) > 0 {
			return data, nil
		}
		if err == nil {
			commandFound = true
			continue
		}
		if errors.Is(err, exec.ErrNotFound) {
			continue
		}
		commandFound = true
		if ctx.Err() != nil {
			return nil, clipboardContextError(ctx.Err())
		}
		if errors.Is(err, errClipboardTooLarge) {
			return nil, errClipboardTooLarge
		}
	}
	if !commandFound {
		return nil, errClipboardUnavailable
	}
	return nil, errors.New("Linux clipboard does not contain a supported image")
}

var errClipboardTooLarge = errors.New("clipboard image is too large")

func runClipboardCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.New("could not read clipboard image")
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxInputBytes+1))
	if len(data) > maxInputBytes || readErr != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if len(data) > maxInputBytes {
		return nil, errClipboardTooLarge
	}
	if readErr != nil || waitErr != nil {
		return nil, errors.New("clipboard command failed")
	}
	return data, nil
}
