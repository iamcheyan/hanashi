//go:build linux || darwin

package store

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// Darwin's flock is per process, so threads in one process do not wait on
// each other. This mutex covers that gap. flock still covers other processes.
var (
	processMu   sync.Mutex
	processHeld sync.Map // *os.File -> struct{}
)

func holdProcessLock(f *os.File) error {
	processMu.Lock()
	processHeld.Store(f, struct{}{})
	return nil
}

func releaseProcessLock(f *os.File) {
	if f == nil {
		return
	}
	if _, ok := processHeld.LoadAndDelete(f); ok {
		processMu.Unlock()
	}
}

func unlockSession(f *os.File) {
	if f == nil {
		return
	}
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
	releaseProcessLock(f)
	_ = f.Close()
}
