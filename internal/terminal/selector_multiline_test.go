//go:build linux

package terminal

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/sys/unix"
)

func openPTY(t *testing.T, keys string) *os.File {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no PTY: %v", err)
	}
	t.Cleanup(func() { unix.Close(master) })
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open pty slave: %v", err)
	}
	t.Cleanup(func() { slave.Close() })
	if _, err := unix.Write(master, []byte(keys)); err != nil {
		t.Fatal(err)
	}
	return slave
}

func TestSelectRendersMultiLineTitle(t *testing.T) {
	// Down once to select the approval action, then Enter.
	slave := openPTY(t, "\x1b[B\r")
	var out strings.Builder
	ed := New(slave, &out)
	idx, err := ed.Select("✓ Full harness approval\n✓ shell · rm -rf build", []string{"Cancel", "Allow once"})
	if err != nil || idx != 1 {
		t.Fatalf("select = %d, %v", idx, err)
	}
	frame := out.String()
	tail := frame[strings.LastIndex(frame, "✓ Full harness approval"):]
	if !strings.Contains(tail, "✓ shell · rm -rf build") {
		t.Fatalf("multi-line title collapsed: %q", frame)
	}
	if strings.Contains(frame, "✓ Full harness approval ✓ shell") {
		t.Fatalf("title rows were joined: %q", frame)
	}
}

func TestConfirmUsesDirectYesNoPrompt(t *testing.T) {
	slave := openPTY(t, "y\n")
	var out strings.Builder
	ed := New(slave, &out)
	allowed, err := ed.Confirm("⚠ Full harness approval\n✓ shell · cd /home && find .\nRead-only command chain", "Allow once? [y] allow · [N/Enter/Esc] cancel")
	if err != nil || !allowed {
		t.Fatalf("Confirm = %v, %v", allowed, err)
	}
	frame := out.String()
	if !strings.Contains(frame, "Allow once?") || !strings.Contains(frame, "cd /home && find") {
		t.Fatalf("direct confirmation prompt missing details: %q", frame)
	}
	if strings.Contains(frame, "→ Cancel") || strings.Contains(frame, "autocomplete") {
		t.Fatalf("confirmation was rendered as a selection menu: %q", frame)
	}
}

func TestConfirmShowsLongCommandInScrollableFloatingCard(t *testing.T) {
	slave := openPTY(t, "\x1b[6~\x1b[6~\x1b[6~y")
	var out strings.Builder
	ed := New(slave, &out)
	ed.HeaderRows = 2
	ed.ComposerRows = 4
	ed.bottom = func(int) []string { return []string{"footer", "status"} }
	ed.anchor.active = true
	ed.anchor.height = 24
	ed.anchor.lines = 2
	ed.anchor.topLines = 2
	ed.anchor.composer = 4

	command := "find . -maxdepth 2 -type f " + strings.Repeat("-name '*.go' ", 200) + "END_OF_COMMAND"
	allowed, err := ed.Confirm("⚠ Full harness approval\n✓ shell · "+command, "Allow once? [y] allow · [N/Enter/Esc] cancel")
	if err != nil || !allowed {
		t.Fatalf("Confirm = %v, %v", allowed, err)
	}
	plain := ansi.Strip(out.String())
	if !strings.Contains(plain, "find . -maxdepth 2 -type f") || !strings.Contains(plain, "END_OF_COMMAND") {
		t.Fatalf("confirmation did not show the entire command: %q", plain)
	}
	if ed.ComposerRows != 4 || ed.anchor.composer != 4 {
		t.Fatalf("floating confirmation changed composer layout: editor=%d anchor=%d", ed.ComposerRows, ed.anchor.composer)
	}
}
