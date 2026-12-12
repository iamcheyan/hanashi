package terminal

import (
	"context"
	"errors"
	"io"
	"time"

	"golang.org/x/term"
)

func busyBrowserAction(policy *BrowserPolicy, k key, text string) string {
	if k == 3 {
		// Ctrl+C is the dedicated interrupt key; Esc belongs to the Vim-mode
		// navigation language and never cancels generation.
		return "interrupt"
	}
	if k == keyBrowse || k == 0x1b || k == keyText && policy != nil && policy.Bindings[text] == "browse" {
		return "browse"
	}
	return ""
}

// WatchBusyBrowser listens for interruption, busy queue submission, and the
// plugin's browse binding while a model is running.
func (e *Editor) WatchBusyBrowser(ctx context.Context, stop <-chan struct{}, pause <-chan bool, before, after func(), interrupt func(), saved *[]Part, uiLock func() func()) error {
	if e == nil || e.in == nil || (e.BrowserPolicy == nil && e.OnScroll == nil && e.OnScrollLines == nil && e.BusyQueue == nil) || e.Transcript == nil || !term.IsTerminal(int(e.in.Fd())) {
		return nil
	}
	fd := int(e.in.Fd())
	e.input.fd = fd
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, state)
	_, _ = io.WriteString(e.out, "\x1b[?2004h")
	defer io.WriteString(e.out, "\x1b[?2004l")
	s := screen{out: e.out, fd: fd, bottom: e.bottom, top: e.top, anchor: &e.anchor, color: e.Color, placeholder: e.Placeholder, header: e.HeaderRows, composer: e.ComposerRows, restore: e.RestoreFrame, restoreRegion: e.RestoreRegion, paintOverlay: e.PaintOverlay, paintBody: e.PaintBody}
	e.activeScreen = &s
	defer func() { e.activeScreen = nil }()
	paused := false
	d := newDraft(*saved)
	defer func() { *saved = d.parts() }()
	repaint := func() error {
		unlock := uiLock()
		defer unlock()
		if e.ComposerRows == 0 {
			return nil
		}
		return s.redraw(prompt, d.cells, d.pos, e.draftLabel)
	}
	if err := repaint(); err != nil {
		return err
	}
	for {
		if paused {
			select {
			case <-ctx.Done():
				return nil
			case <-stop:
				return nil
			case paused = <-pause:
				continue
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-stop:
			return nil
		case paused = <-pause:
			continue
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
		select {
		case <-ctx.Done():
			return nil
		case <-stop:
			return nil
		case paused = <-pause:
			continue
		default:
		}
		k, text, readErr := e.input.nextRaw()
		if readErr != nil {
			return readErr
		}
		if k == 0x1b && e.wheelScrollInterrupted(k) {
			continue
		}
		if k != keyWheelUp && k != keyWheelDown && k != 0x1b {
			e.wheelSuppressedUntil = time.Time{}
		}
		if k == 15 && e.BusyHotkey != nil && e.BusyHotkey(byte(k)) {
			continue
		}
		if k == keyMousePress || k == keyMouseDrag || k == keyMouseRelease {
			unlock := uiLock()
			e.handleTranscriptMouse(k, text)
			unlock()
			continue
		}
		if e.scrollChat(k) {
			continue
		}
		if e.BusyQueue != nil && k != keyBrowse && k != 0x1b {
			if !e.busyKeyDraft(k, text, &d) {
				if interrupt != nil {
					interrupt()
				}
			} else if err := repaint(); err != nil {
				return err
			}
			continue
		}

		switch busyBrowserAction(e.BrowserPolicy, k, text) {
		case "interrupt":
			e.input.alt = false
			if interrupt != nil {
				interrupt()
			}
			continue
		case "browse":
			if e.BrowserPolicy == nil {
				continue
			}
			if before != nil {
				before()
			}
			previousTranscript, previousExport := e.Transcript, e.TranscriptExport
			e.Transcript, e.TranscriptExport = previousTranscript, nil
			browseErr := e.browseTranscriptUntil(fd, pause)
			e.Transcript, e.TranscriptExport = previousTranscript, previousExport
			s.composerRows = nil
			e.PaintTop()
			if after != nil {
				after()
			}
			if errors.Is(browseErr, errBusyBrowserPaused) {
				paused = true
				continue
			}
			if browseErr != nil {
				return browseErr
			}
			continue
		}
		if k != keyIgnore {
			e.input.enqueue(k, text)
		}
	}
}

// DiscardQueuedBusyInput clears keys typed while the model was active before
// presenting a security-sensitive confirmation prompt.
func (e *Editor) DiscardQueuedBusyInput() {
	if e != nil {
		e.input.discardPending()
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
