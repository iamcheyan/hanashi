package terminal

import "testing"

func TestBusyDraftEditingAndSubmissionModes(t *testing.T) {
	var gotText string
	var gotFollowUp bool
	e := Editor{BusyQueue: func(parts []Part, followUp bool) { gotText, gotFollowUp = parts[0].Text, followUp }}
	d := draft{}
	e.busyKeyDraft(keyText, "ab", &d)
	e.busyKeyDraft(keyLeft, "", &d)
	e.busyKeyDraft(keyText, "X", &d)
	e.busyKeyDraft(keyBackspace, "", &d)
	if d.plainText() != "ab" {
		t.Fatalf("edited draft = %q, want ab", d.plainText())
	}
	e.busyKeyDraft(keyHome, "", &d)
	e.busyKeyDraft(keyText, "!", &d)
	e.busyKeyDraft(13, "", &d)
	if gotText != "!ab" || gotFollowUp {
		t.Fatalf("Enter submitted (%q, follow-up=%v)", gotText, gotFollowUp)
	}
	e.busyKeyDraft(keyText, "later", &d)
	e.busyKeyDraft(keyFollowUp, "", &d)
	if gotText != "later" || !gotFollowUp {
		t.Fatalf("Alt+Enter submitted (%q, follow-up=%v)", gotText, gotFollowUp)
	}
}
