//go:build !windows

package terminal

import (
	"golang.org/x/sys/unix"
	"time"
)

func waitTerminalInput(fd int, timeout time.Duration) (bool, error) {
	millis := int(timeout.Milliseconds())
	if millis < 1 {
		millis = 1
	}
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, millis)
	if err != nil {
		return false, err
	}
	return n > 0 && fds[0].Revents&unix.POLLIN != 0, nil
}
