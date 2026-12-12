//go:build linux

package terminal

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openScrollPTY(t *testing.T) (int, *os.File) {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no PTY: %v", err)
	}
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		unix.Close(master)
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		unix.Close(master)
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR, 0)
	if err != nil {
		unix.Close(master)
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(master); slave.Close() })
	return master, slave
}

func waitForRawPTY(t *testing.T, slave *os.File) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
		if err == nil && state.Lflag&unix.ICANON == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("terminal reader did not enter raw mode")
}

func TestStandaloneReaderEnablesMouseWheelAndRestoresIt(t *testing.T) {
	master, slave := openScrollPTY(t)
	var out bytes.Buffer
	editor := New(slave, &out)
	policy := DefaultBrowserPolicy()
	editor.BrowserPolicy = &policy
	var transcript strings.Builder
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&transcript, "row %02d\n", i)
	}
	editor.Transcript = func(int) string { return transcript.String() }
	var finalTop int
	editor.TranscriptPosition = func(top int) { finalTop = top }
	result := make(chan error, 1)
	go func() { result <- editor.BrowseTranscript(editor.Transcript) }()
	waitForRawPTY(t, slave)
	if _, err := unix.Write(master, []byte("\x1b[<64;12;8Mq")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reader did not consume wheel and quit events")
	}
	if finalTop >= 57 {
		t.Fatalf("wheel did not move reader viewport upward: top=%d", finalTop)
	}
	if !strings.Contains(out.String(), "\x1b[?1000h\x1b[?1002h\x1b[?1006h") || !strings.Contains(out.String(), "\x1b[?1006l\x1b[?1002l\x1b[?1000l") {
		t.Fatalf("standalone reader did not scope mouse reporting to its screen: %q", out.String())
	}
}

func TestBusyGenerationWatcherScrollsOnMouseWheel(t *testing.T) {
	master, slave := openScrollPTY(t)
	editor := New(slave, slave)
	editor.Transcript = func(int) string { return "ongoing response" }
	scrolled := make(chan int, 1)
	editor.OnScrollLines = func(lines int) { scrolled <- lines }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	done := make(chan error, 1)
	var saved []Part
	go func() {
		done <- editor.WatchBusyBrowser(ctx, stop, nil, nil, nil, cancel, &saved, func() func() { return func() {} })
	}()
	waitForRawPTY(t, slave)
	if _, err := unix.Write(master, []byte("\x1b[<64;12;8M")); err != nil {
		t.Fatal(err)
	}
	select {
	case lines := <-scrolled:
		if lines != 3 {
			t.Fatalf("wheel scroll step=%d, want 3", lines)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("busy generation watcher did not deliver wheel scroll")
	}
	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("busy generation watcher did not stop")
	}
}

func TestStandaloneTranscriptBrowserUsesRawNavigationAndRestoresMode(t *testing.T) {
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no PTY: %v", err)
	}
	defer unix.Close(master)
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	editor := New(slave, slave)
	policy := DefaultBrowserPolicy()
	editor.BrowserPolicy = &policy
	editor.Transcript = func(int) string { return "one\ntwo\nthree" }
	result := make(chan error, 1)
	go func() { result <- editor.BrowseTranscript(editor.Transcript) }()
	time.Sleep(80 * time.Millisecond)
	if _, err := unix.Write(master, []byte("kq")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("browser did not consume navigation keys without Enter")
	}
	state, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if state.Lflag&unix.ICANON == 0 || state.Lflag&unix.ECHO == 0 {
		t.Fatalf("terminal mode not restored: %#x", state.Lflag)
	}
	if err := unix.SetNonblock(master, true); err != nil {
		t.Fatal(err)
	}
	var outputBuilder strings.Builder
	buf := make([]byte, 65536)
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		n, readErr := unix.Read(master, buf)
		if readErr == nil {
			outputBuilder.Write(buf[:n])
		} else if readErr != unix.EAGAIN && readErr != unix.EWOULDBLOCK {
			t.Fatal(readErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	output := outputBuilder.String()
	if !strings.Contains(output, "\x1b[2;1H") || !strings.Contains(output, "\x1b[?1049h") || strings.Contains(output, PromptPrefix) || !strings.HasSuffix(output, "\x1b[?1049l\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[5 q\x1b[?25h") {
		t.Fatalf("browser did not render/restore full screen: %q", output)
	}
}
