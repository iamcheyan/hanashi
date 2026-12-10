// Package update installs verified binaries from the latest stable hoshi release.
package update

import (
	"context"
	"fmt"
	"io"
	"runtime"
)

// Supported reports whether this build can replace its own executable.
func Supported() bool {
	return (runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows") &&
		(runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")
}

// Check fetches the latest stable release and reports whether it is newer than
// current. It does not download or install anything.
func Check(ctx context.Context, current string) (tag string, available bool, err error) {
	if !Supported() {
		return "", false, fmt.Errorf("self-update is unavailable on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	var version []string
	if current != "dev" && current != "(devel)" {
		version, err = parseVersion(current)
		if err != nil {
			return "", false, fmt.Errorf("current version: %w", err)
		}
	}
	client := newClient()
	defer client.CloseIdleConnections()
	rel, err := latest(ctx, client)
	if err != nil {
		return "", false, fmt.Errorf("check latest release: %w", err)
	}
	candidate, err := parseVersion(rel.Tag)
	if err != nil || candidate[4] != "" || rel.Draft || rel.Prerelease {
		return "", false, fmt.Errorf("latest release is not a stable semantic version: %q", rel.Tag)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	if _, err := rel.findPlatformAsset(runtime.GOOS, runtime.GOARCH, ext); err != nil {
		return "", false, err
	}
	return rel.Tag, isNewer(candidate, version), nil
}

type Stage uint8

const (
	Checking Stage = iota
	Checksums
	Downloading
	Verifying
	Installing
)

// Progress receives the current stage and byte counts for the release binary.
type Progress func(stage Stage, done, total int64)

func (p Progress) report(stage Stage, done, total int64) {
	if p != nil {
		p(stage, done, total)
	}
}

// Run checks for a newer stable release and replaces the running executable on
// Linux, macOS, and Windows amd64 or arm64. A current version of "dev" or "(devel)" is older than any
// stable release. Output is best effort; a completed install is not an error
// just because its status message could not be written.
func Run(ctx context.Context, current string, out io.Writer, progress Progress) error {
	if !Supported() {
		return fmt.Errorf("self-update is unavailable on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return runPlatform(ctx, current, out, progress)
}
