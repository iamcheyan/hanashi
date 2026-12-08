//go:build !linux && !darwin

package store

import "os"

func unlockPreferences(f *os.File) { _ = f.Close() }
func unlockSession(f *os.File) {
	if f != nil {
		_ = f.Close()
	}
}
func lockPreferences(dir *os.File, write bool) (*os.File, error) {
	return lockPortable(dir, ".preferences.lock", write)
}
