package main

import (
	"bytes"
	"testing"

	"github.com/iamcheyan/hoshi/internal/terminal"
)

func TestQueueRestoreDropAndClear(t *testing.T) {
	var out bytes.Buffer
	a := app{out: &out, lang: "en", queued: []queuedMessage{{Text: "first"}, {Text: "second", FollowUp: true}}}
	a.queueCommand([]string{"drop", "1"})
	if got := a.queuedMessages(); len(got) != 1 || got[0].Text != "second" {
		t.Fatalf("after drop: %#v", got)
	}
	a.queueCommand([]string{"restore"})
	if len(a.queuedMessages()) != 0 {
		t.Fatal("restore should remove restored messages from queue")
	}
	want := []terminal.Part{{Text: "second"}}
	if len(a.draft) != len(want) || a.draft[0].Text != want[0].Text {
		t.Fatalf("restored draft: %#v", a.draft)
	}
	a.queued = []queuedMessage{{Text: "third"}}
	a.queueCommand([]string{"clear"})
	if len(a.queuedMessages()) != 0 {
		t.Fatal("clear left messages queued")
	}
}

func TestQueueConsumesSteeringBeforeEarlierFollowUp(t *testing.T) {
	a := app{}
	a.enqueueMessage([]terminal.Part{{Text: "later"}}, true)
	a.enqueueMessage([]terminal.Part{{Text: "now"}}, false)
	if got := a.takeQueuedPrompts(false); len(got) != 1 || got[0].Text != "now" {
		t.Fatalf("steering=%v", got)
	}
	if got := a.takeQueuedPrompts(true); len(got) != 1 || got[0].Text != "later" {
		t.Fatalf("follow-up=%v", got)
	}
}
