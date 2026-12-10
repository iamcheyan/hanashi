package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
)

func copyText(text string) error {
	var candidates [][]string
	switch runtime.GOOS {
	case "darwin":
		candidates = [][]string{{"pbcopy"}}
	case "windows":
		candidates = [][]string{{"clip.exe"}}
	default:
		candidates = [][]string{{"wl-copy", "--type", "text/plain;charset=utf-8"}, {"xclip", "-selection", "clipboard"}}
	}
	for _, candidate := range candidates {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		cmd := exec.CommandContext(ctx, candidate[0], candidate[1:]...)
		cmd.Stdin = strings.NewReader(text)
		if runtime.GOOS == "windows" {
			// clip.exe accepts UTF-16LE on redirected stdin.
			data := []byte{0xff, 0xfe}
			for _, unit := range utf16.Encode([]rune(text)) {
				data = binary.LittleEndian.AppendUint16(data, unit)
			}
			cmd.Stdin = bytes.NewReader(data)
		}
		err := cmd.Run()
		cancel()
		if err == nil {
			return nil
		}
	}
	return errors.New("could not write to the system clipboard")
}
