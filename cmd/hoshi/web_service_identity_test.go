package main

import (
	"os"
	"testing"

	"github.com/iamcheyan/hoshi/internal/store"
)

func TestWebServiceRefusesUnrelatedProcess(t *testing.T) {
	cfg := store.Settings{StateDir: t.TempDir()}
	if err := saveWebServiceState(cfg, webServiceState{PID: os.Getpid(), Address: "127.0.0.1:12345"}); err != nil {
		t.Fatal(err)
	}
	if webServiceRunning(cfg) {
		t.Fatal("claimed unrelated process")
	}
	if err := stopDetachedWebService(cfg); err == nil {
		t.Fatal("must not signal unrelated process")
	}
}

func TestStopMissingWebServiceIsIdempotent(t *testing.T) {
	if err := stopDetachedWebService(store.Settings{StateDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
}
