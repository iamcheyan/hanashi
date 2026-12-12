//go:build linux

package terminal

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/theme"
	"golang.org/x/sys/unix"
)

type lockedOutput struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *lockedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
func (w *lockedOutput) String() string { w.mu.Lock(); defer w.mu.Unlock(); return w.b.String() }
func (w *lockedOutput) Len() int       { w.mu.Lock(); defer w.mu.Unlock(); return w.b.Len() }

func TestFullscreenSelectorUsesStablePanelAndRestoresChat(t *testing.T) {
	theme.Set("blue")
	t.Cleanup(func() { theme.Set("default") })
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
	slave, err := os.OpenFile("/dev/pts/"+itoa(number), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	var out lockedOutput
	e := New(slave, &out)
	e.InAltScreen = true
	e.Color = true
	e.ComposerRows = 1
	e.anchor = bottomAnchor{width: 80, height: 24, lines: 1, composer: 1, active: true}
	e.RestoreFrame = func() { _, _ = out.Write([]byte("RESTORED-CHAT")) }
	items := make([]string, 30)
	for i := range items {
		items[i] = "session-entry-" + itoa(i)
	}
	result := make(chan int, 1)
	go func() { idx, _ := e.Select("Resume Session", items); result <- idx }()
	time.Sleep(80 * time.Millisecond)
	frame := out.String()
	plain := ansi.Strip(frame)
	if strings.Contains(plain, "[38;5;51m") || strings.Contains(plain, "[39m") || strings.Contains(plain, "[0▐") {
		t.Fatalf("selector exposed or corrupted color sequences: %q", plain)
	}
	if !strings.Contains(frame, "▐\x1b[0m") {
		t.Fatalf("scrollbar damaged row reset: %q", frame)
	}
	if !strings.Contains(frame, "┌") || !strings.Contains(frame, "└") || !strings.Contains(frame, "Resume Session") {
		t.Fatalf("selector panel missing: %q", frame)
	}
	initial := len(frame)
	_, _ = unix.Write(master, []byte("\x1b[B"))
	time.Sleep(40 * time.Millisecond)
	if out.Len()-initial > initial {
		t.Fatalf("selection redraw rewrote a full frame (%d > %d)", out.Len()-initial, initial)
	}
	_, _ = unix.Write(master, []byte("session-entry-2\r"))
	select {
	case idx := <-result:
		if idx != 2 {
			t.Fatalf("selected %d, want 2", idx)
		}
	case <-time.After(time.Second):
		t.Fatal("filter selection did not return")
	}
	if !strings.Contains(out.String(), "RESTORED-CHAT") {
		t.Fatal("selector did not restore chat frame")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [24]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
