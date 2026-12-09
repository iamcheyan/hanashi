package update

import (
	"runtime"
	"testing"
)

func TestSupportedPlatforms(t *testing.T) {
	want := (runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows") &&
		(runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")
	if got := Supported(); got != want {
		t.Fatalf("Supported() = %t, want %t on %s/%s", got, want, runtime.GOOS, runtime.GOARCH)
	}
}
