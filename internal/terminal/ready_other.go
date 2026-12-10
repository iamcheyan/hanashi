//go:build !linux && !darwin && !windows

package terminal

import "time"

// Windows and macOS terminals do not expose Linux poll flags through x/sys/unix.
// The buffered reader is checked before this helper; a short sleep keeps escape
// sequence detection responsive without making the package platform-specific.
func readyFD(_ int, ms int) bool {
	if ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	return false
}
