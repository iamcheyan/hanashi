package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
)

func isOwnedWebService(state webServiceState) bool {
	if state.PID <= 0 {
		return false
	}
	root := fmt.Sprintf("/proc/%d", state.PID)
	data, err := os.ReadFile(filepath.Join(root, "cmdline"))
	if err != nil {
		return false
	}
	args := bytes.Split(bytes.TrimSuffix(data, []byte{0}), []byte{0})
	if len(args) != 4 || string(args[1]) != "--web" || string(args[2]) != "--web-addr" || string(args[3]) != state.Address {
		return false
	}
	exe, err := os.Stat(filepath.Join(root, "exe"))
	if err != nil {
		return false
	}
	self, err := os.Stat(webServiceExecutable())
	return err == nil && os.SameFile(exe, self)
}
