//go:build !windows

package session

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockSessionFile(file *os.File) error {
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX)
		if err != unix.EINTR {
			return err
		}
	}
}
