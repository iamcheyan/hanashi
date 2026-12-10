package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBackgroundManagerTracksProgressAndCompletion(t *testing.T) {
	manager := newBackgroundManager()
	started := make(chan struct{})
	finish := make(chan struct{})
	if !manager.Start("font", "font download", func(_ context.Context, report func(string, int64, int64)) (any, error) {
		report("Downloading font", 3, 10)
		close(started)
		<-finish
		return "installed", nil
	}, nil) {
		t.Fatal("background job did not start")
	}
	<-started
	if manager.Start("font", "duplicate", func(context.Context, func(string, int64, int64)) (any, error) {
		return nil, nil
	}, nil) {
		t.Fatal("duplicate background job started")
	}
	active := manager.Active()
	if len(active) != 1 || active[0].Progress.Done != 3 || active[0].Progress.Total != 10 {
		t.Fatalf("progress = %#v", active)
	}
	close(finish)
	deadline := time.Now().Add(time.Second)
	var completed []backgroundJob
	for len(completed) == 0 && time.Now().Before(deadline) {
		completed = manager.TakeFinished()
		time.Sleep(time.Millisecond)
	}
	manager.Close()
	if len(completed) != 1 || completed[0].Err != nil || completed[0].Result != "installed" {
		t.Fatalf("completed jobs = %#v", completed)
	}
}

func TestBackgroundManagerCancelsJobsOnClose(t *testing.T) {
	manager := newBackgroundManager()
	canceled := make(chan struct{})
	if !manager.Start("index", "index", func(ctx context.Context, _ func(string, int64, int64)) (any, error) {
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}, nil) {
		t.Fatal("background job did not start")
	}
	manager.Close()
	select {
	case <-canceled:
	default:
		t.Fatal("background job did not receive cancellation")
	}
	jobs := manager.TakeFinished()
	if len(jobs) != 1 || !errors.Is(jobs[0].Err, context.Canceled) {
		t.Fatalf("finished jobs = %#v", jobs)
	}
}
