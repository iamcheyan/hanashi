//go:build linux

package images

import (
	"context"
	"image"
	"os"
	"path/filepath"
	"testing"
)

func TestPasteReadsLinuxClipboardPNG(t *testing.T) {
	bin := t.TempDir()
	imagePath := writeImage(t, "clipboard.png", pngBytes(t, image.NewRGBA(image.Rect(0, 0, 40, 20))))
	if err := os.WriteFile(filepath.Join(bin, "wl-paste"), []byte("#!/bin/sh\nexec /bin/cat \"$TEST_CLIPBOARD_IMAGE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TEST_CLIPBOARD_IMAGE", imagePath)
	attachment, err := Paste(context.Background(), 100, 2000)
	if err != nil || attachment.Format != "png" || attachment.Width != 40 || attachment.Height != 20 {
		t.Fatalf("got %s %dx%d, %v", attachment.Format, attachment.Width, attachment.Height, err)
	}
}

func TestReadLinuxClipboardRequiresAnImageReader(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("WSL_INTEROP", "")
	if _, err := readSystemClipboard(context.Background()); err == nil || err.Error() != "clipboard image paste requires wl-paste or xclip" {
		t.Fatalf("unexpected error: %v", err)
	}
}
