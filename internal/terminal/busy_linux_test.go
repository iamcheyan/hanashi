package terminal

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestBusyInputDisablesEchoAndDiscardsTypedAhead(t *testing.T) {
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
	restore, err := editor.BeginBusyInput()
	if err != nil {
		t.Fatal(err)
	}
	before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		restore()
		t.Fatal(err)
	}
	if before.Lflag&unix.ECHO != 0 || before.Lflag&unix.ISIG == 0 {
		restore()
		t.Fatalf("busy mode echo/signal flags: %x", before.Lflag)
	}
	if _, err := unix.Write(master, []byte("typed during generation\n")); err != nil {
		restore()
		t.Fatal(err)
	}
	restore()
	after, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if after.Lflag&unix.ECHO == 0 {
		t.Fatal("terminal echo was not restored")
	}
	// Polling the slave is bounded and does not block on Go's fd poller.
	poll := []unix.PollFd{{Fd: int32(slave.Fd()), Events: unix.POLLIN}}
	if n, err := unix.Poll(poll, 50); err != nil || n != 0 {
		t.Fatalf("pending input after restore: poll=%d err=%v", n, err)
	}
}
