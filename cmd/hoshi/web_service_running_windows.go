//go:build windows

package main

import (
	"github.com/iamcheyan/hoshi/internal/store"
	"os"
)

func webServiceRunning(cfg store.Settings) bool {
	state, err := readWebServiceState(cfg)
	if err != nil || state.PID < 1 {
		return false
	}
	_, err = os.FindProcess(state.PID)
	return err == nil
}
