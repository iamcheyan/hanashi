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
	"golang.org/x/term"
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

func TestPTYDecodesStandaloneEscapeAfterMouseWheel(t *testing.T) {
	master, slave := openScrollPTY(t)
	ed := New(slave, slave)
	state, err := term.MakeRaw(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer term.Restore(int(slave.Fd()), state)
	ed.input.fd = int(slave.Fd())
	if _, err := unix.Write(master, []byte("\x1b[<64;12;8M")); err != nil {
		t.Fatal(err)
	}
	k, _, err := ed.input.nextRaw()
	if err != nil || k != keyWheelUp {
		t.Fatalf("wheel decode = %v, %v", k, err)
	}
	if _, err := unix.Write(master, []byte("\x1b")); err != nil {
		t.Fatal(err)
	}
	k, _, err = ed.input.nextRaw()
	if err != nil || k != 0x1b {
		t.Fatalf("standalone Esc decode after wheel = %v, %v", k, err)
	}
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

func TestBusyGenerationMouseWheelMovesChatViewport(t *testing.T) {
	master, slave := openScrollPTY(t)
	var screen bytes.Buffer
	window := NewChatWindow(&screen, func() (int, int, int) { return 80, 1, 6 })
	_, _ = window.Write([]byte("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"))
	editor := New(slave, slave)
	editor.Transcript = window.Transcript
	editor.OnScrollLines = window.QueueScrollLines
	editor.OnCancelScroll = window.CancelPendingScroll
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
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		window.mu.Lock()
		offset := window.offset
		window.mu.Unlock()
		if offset > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	window.mu.Lock()
	offset := window.offset
	window.mu.Unlock()
	if offset != 3 {
		t.Fatalf("busy-generation wheel changed ChatWindow offset to %d, want 3", offset)
	}
	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop")
	}
}

func TestBusyGenerationEscapeStopsRapidWheelBurst(t *testing.T) {
	master, slave := openScrollPTY(t)
	var screen bytes.Buffer
	window := NewChatWindow(&screen, func() (int, int, int) { return 80, 1, 6 })
	_, _ = window.Write([]byte("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"))
	editor := New(slave, slave)
	editor.Transcript = window.Transcript
	wheelSeen := make(chan struct{}, 16)
	editor.OnScrollLines = func(lines int) {
		window.QueueScrollLines(lines)
		wheelSeen <- struct{}{}
	}
	cancelledScroll := make(chan int, 1)
	editor.OnCancelScroll = func() {
		window.CancelPendingScroll()
		window.mu.Lock()
		cancelledScroll <- window.offset
		window.mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	done := make(chan error, 1)
	interrupted := make(chan struct{}, 1)
	var saved []Part
	go func() {
		done <- editor.WatchBusyBrowser(ctx, stop, nil, nil, nil, func() { interrupted <- struct{}{} }, &saved, func() func() { return func() {} })
	}()
	waitForRawPTY(t, slave)
	burst := strings.Repeat("\x1b[<64;12;8M", 8)
	if _, err := unix.Write(master, []byte(burst)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		select {
		case <-wheelSeen:
		case <-time.After(2 * time.Second):
			t.Fatalf("received only %d wheel events", i)
		}
	}
	if _, err := unix.Write(master, []byte("\x1b")); err != nil {
		t.Fatal(err)
	}
	var offset int
	select {
	case offset = <-cancelledScroll:
	case <-time.After(2 * time.Second):
		t.Fatal("Esc did not stop the rapid wheel burst")
	}
	time.Sleep(350 * time.Millisecond)
	window.mu.Lock()
	after := window.offset
	window.mu.Unlock()
	if after != offset {
		t.Fatalf("scroll continued after Esc: offset changed from %d to %d", offset, after)
	}
	select {
	case <-interrupted:
		t.Fatal("Esc used to stop wheel movement must not interrupt generation")
	default:
	}
	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop")
	}
}

func TestBusyGenerationMouseDragCopiesVisibleLiveText(t *testing.T) {
	master, slave := openScrollPTY(t)
	editor := New(slave, slave)
	editor.InAltScreen = true
	editor.anchor = bottomAnchor{active: true, height: 24, lines: 1}
	editor.Transcript = func(int) string { return "old saved text" }
	editor.MouseRows = func() []string { return []string{"live answer", "second line"} }
	editor.BusyQueue = func([]Part, bool) {}
	copied := make(chan string, 1)
	editor.TranscriptCopy = func(text string) error { copied <- text; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	done := make(chan error, 1)
	var saved []Part
	go func() {
		done <- editor.WatchBusyBrowser(ctx, stop, nil, nil, nil, cancel, &saved, func() func() { return func() {} })
	}()
	waitForRawPTY(t, slave)
	if _, err := unix.Write(master, []byte("\x1b[<0;1;1M\x1b[<32;4;1M\x1b[<0;4;1m")); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-copied:
		if text != "live" {
			t.Fatalf("copied %q, want live", text)
		}
	case <-time.After(2 * time.Second):
		t.Error("generation watcher ignored drag-copy")
	}
	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop")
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
