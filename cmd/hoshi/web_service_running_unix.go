//go:build !windows

package main

import (
	"github.com/iamcheyan/hoshi/internal/store"
	"os"
	"syscall"
)

func webServiceRunning(cfg store.Settings) bool {
	state, err := readWebServiceState(cfg)
	if err != nil || state.PID < 1 {
		return false
	}
	p, err := os.FindProcess(state.PID)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}
