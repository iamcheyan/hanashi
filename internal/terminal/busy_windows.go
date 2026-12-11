package terminal

import "golang.org/x/sys/windows"

func busyTerminal(fd int) (func(), error) {
	handle := windows.Handle(fd)
	var old uint32
	if err := windows.GetConsoleMode(handle, &old); err != nil {
		return nil, err
	}
	if err := windows.SetConsoleMode(handle, old&^windows.ENABLE_ECHO_INPUT); err != nil {
		return nil, err
	}
	return func() {
		_ = windows.FlushConsoleInputBuffer(handle)
		_ = windows.SetConsoleMode(handle, old)
	}, nil
}
