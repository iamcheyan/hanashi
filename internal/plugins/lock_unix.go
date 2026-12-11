//go:build !windows

package plugins

import (
	"golang.org/x/sys/unix"
	"os"
)

func lockRegistryFile(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX)
}
