package terminal

import "golang.org/x/sys/unix"

func busyTerminal(fd int) (func(), error) {
	old, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return nil, err
	}
	busy := *old
	busy.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, &busy); err != nil {
		return nil, err
	}
	return func() {
		_ = unix.IoctlSetInt(fd, unix.TIOCFLUSH, unix.TCIFLUSH)
		_ = unix.IoctlSetTermios(fd, unix.TIOCSETA, old)
	}, nil
}
