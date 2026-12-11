package terminal

import (
	"golang.org/x/sys/windows"
	"time"
)

func waitTerminalInput(fd int, timeout time.Duration) (bool, error) {
	millis := uint32(timeout.Milliseconds())
	if millis < 1 {
		millis = 1
	}
	result, err := windows.WaitForSingleObject(windows.Handle(fd), millis)
	if err != nil {
		return false, err
	}
	return result == windows.WAIT_OBJECT_0, nil
}
