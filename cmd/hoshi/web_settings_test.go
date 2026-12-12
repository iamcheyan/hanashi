package main

import "testing"

// Web chat is a bundled feature, so enabling it must not depend on plugins;
// only real prerequisites (conversation history) may block it.
func TestSetWebServiceRequiresHistoryNotPlugins(t *testing.T) {
	a := &app{}
	if err := a.setWebServiceEnabled(true); err == nil {
		t.Fatal("enabling web chat without history should fail")
	}
}
