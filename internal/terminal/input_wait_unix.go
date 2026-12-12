//go:build !windows

package terminal

import (
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

func waitTerminalInput(fd int, timeout time.Duration) (bool, error) {
	millis := int(timeout.Milliseconds())
	if millis < 1 {
		millis = 1
	}
	deadline := time.Now().Add(time.Duration(millis) * time.Millisecond)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		wait := int(remaining.Milliseconds())
		if wait < 1 {
			wait = 1
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, wait)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		return n > 0 && fds[0].Revents&unix.POLLIN != 0, nil
	}
}
