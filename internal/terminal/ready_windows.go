//go:build windows

package terminal

import "golang.org/x/sys/windows"

func readyFD(fd, ms int) bool {
	result, err := windows.WaitForSingleObject(windows.Handle(fd), uint32(ms))
	return err == nil && result == windows.WAIT_OBJECT_0
}
