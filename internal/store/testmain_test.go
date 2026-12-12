package store

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hoshi-store-test-pi-agent-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("PI_CODING_AGENT_DIR", dir); err != nil {
		_ = os.RemoveAll(dir)
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
