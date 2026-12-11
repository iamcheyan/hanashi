package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

func isOwnedWebService(state webServiceState) bool {
	if state.PID <= 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	script := fmt.Sprintf("Get-CimInstance Win32_Process -Filter 'ProcessId = %d' | Select-Object ExecutablePath,CommandLine | ConvertTo-Json -Compress", state.PID)
	data, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return false
	}
	var process struct{ ExecutablePath, CommandLine string }
	if json.Unmarshal(data, &process) != nil {
		return false
	}
	actual, err := os.Stat(process.ExecutablePath)
	if err != nil {
		return false
	}
	expected, err := os.Stat(webServiceExecutable())
	if err != nil || !os.SameFile(actual, expected) {
		return false
	}
	suffix := " --web --web-addr " + state.Address
	return strings.HasSuffix(process.CommandLine, suffix)
}
