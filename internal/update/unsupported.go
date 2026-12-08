//go:build !linux && !darwin && !windows

package update

import (
	"context"
	"errors"
	"io"
)

func runPlatform(context.Context, string, io.Writer) error {
	return errors.New("self-update is unavailable on this platform")
}
