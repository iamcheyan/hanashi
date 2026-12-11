package terminal

import (
	"context"
	"time"

	"golang.org/x/term"
)

// WatchBusyBrowser listens for Esc while the model is running. Other key events
// are queued for the next editor prompt; Ctrl+C cancels the active request.
func (e *Editor) WatchBusyBrowser(ctx context.Context, stop <-chan struct{}, before, after func(), interrupt func()) error {
	if e == nil || e.in == nil || e.BrowserPolicy == nil || e.Transcript == nil || !term.IsTerminal(int(e.in.Fd())) {
		return nil
	}
	fd := int(e.in.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, state)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-stop:
			return nil
		default:
		}
		if e.input.r.Buffered() == 0 {
			ready, waitErr := waitTerminalInput(fd, 75*time.Millisecond)
			if waitErr != nil {
				return waitErr
			}
			if !ready {
				continue
			}
		}
		k, text, readErr := e.input.nextRaw()
		if readErr != nil {
			return readErr
		}
		if k == 0x1b {
			if before != nil {
				before()
			}
			browseErr := e.BrowseTranscript(e.Transcript)
			e.PaintTop()
			if after != nil {
				after()
			}
			if browseErr != nil {
				return browseErr
			}
			continue
		}
		if k == 3 {
			if interrupt != nil {
				interrupt()
			}
			continue
		}
		if k != keyIgnore {
			e.input.enqueue(k, text)
		}
	}
}

// BeginBusyInput disables echo while the model is running. Restore and discard
// keys typed while busy before the editor accepts another prompt.
func (e *Editor) BeginBusyInput() (func(), error) {
	if e == nil || e.in == nil || !term.IsTerminal(int(e.in.Fd())) {
		return func() {}, nil
	}
	fd := int(e.in.Fd())
	restore, err := busyTerminal(fd)
	if err != nil {
		return nil, err
	}
	return func() {
		e.input.r.Reset(e.in)
		restore()
	}, nil
}
