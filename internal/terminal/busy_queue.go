package terminal

import (
	"errors"
	"slices"
)

func (e *Editor) busyKeyDraft(k key, text string, d *draft) bool {
	switch k {
	case keyText:
		d.insertText(text)
	case keyPaste:
		d.insertPaste(text)
	case keyNewline:
		d.insertText("\n")
	case keyFollowUp, '\r', '\n':
		if d.plainSingleLine() && d.plainText() == "/queue restore" {
			*d = draft{}
			return e.busyKeyDraft(keyDequeue, "", d)
		}
		if len(d.cells) > 0 && e.BusyQueue != nil {
			e.BusyQueue(d.parts(), k == keyFollowUp)
			*d = draft{}
		}
	case keyDequeue:
		if e.BusyRestore != nil {
			if queued := e.BusyRestore(); len(queued) > 0 {
				if parts := d.parts(); len(parts) > 0 {
					queued = append(queued, Part{Text: "\n\n"})
					queued = append(queued, parts...)
				}
				*d = newDraft(queued)
			}
		}
	case keyBackspace, 127:
		d.remove(d.pos - 1)
	case keyDelete:
		d.remove(d.pos)
	case keyLeft, 2:
		d.pos = max(0, d.pos-1)
	case keyRight, 6:
		d.pos = min(len(d.cells), d.pos+1)
	case keyHome, 1:
		d.lineStart()
	case keyEnd, 5:
		d.lineEnd()
	case keyWordLeft:
		d.pos = d.wordBoundary(-1)
	case keyWordRight:
		d.pos = d.wordBoundary(1)
	case 7, 22:
		if e.BusyPaste != nil {
			img, err := e.BusyPaste()
			if err != nil {
				if e.BusyError != nil {
					e.BusyError(err)
				}
				break
			}
			d.seq++
			d.cells = slices.Insert(d.cells, d.pos, cell{Part: Part{Image: &img}, seq: d.seq})
			d.pos++
		}
	case keyPasteTooLarge:
		if e.BusyError != nil {
			e.BusyError(errors.New("text paste exceeds 16 MiB"))
		}
	case 3:
		if len(d.cells) == 0 {
			return false
		}
		*d = draft{}
	}
	return true
}
