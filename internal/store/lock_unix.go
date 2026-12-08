//go:build linux || darwin

package store

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
)

func lockPreferences(dir *os.File, write bool) (*os.File, error) {
	flags, operation := unix.O_RDONLY, unix.LOCK_SH
	if write {
		flags, operation = unix.O_RDWR|unix.O_CREAT, unix.LOCK_EX
	}
	f, err := openRegular(dir, ".preferences.lock", flags)
	if !write && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if write {
		if err := f.Chmod(0600); err != nil {
			f.Close()
			return nil, err
		}
	}
	if err = holdProcessLock(f); err != nil {
		f.Close()
		return nil, err
	}
	for {
		err = unix.Flock(int(f.Fd()), operation)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		releaseProcessLock(f)
		f.Close()
		return nil, err
	}
	return f, nil
}
func unlockPreferences(f *os.File) {
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
	releaseProcessLock(f)
	_ = f.Close()
}
