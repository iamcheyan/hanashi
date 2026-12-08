//go:build !linux

package images

import "context"

func readSystemClipboard(ctx context.Context) ([]byte, error) {
	return readWindowsClipboard(ctx)
}
