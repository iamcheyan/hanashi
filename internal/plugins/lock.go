package plugins

import (
	"os"
	"path/filepath"
)

// Mutations hold this lock across package changes and registry replacement.
// The OS releases it automatically if an installer exits unexpectedly.
func (m *Manager) lockRegistry() (func(), error) {
	if err := os.MkdirAll(m.Root, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(m.Root, ".registry.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockRegistryFile(file); err != nil {
		file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
