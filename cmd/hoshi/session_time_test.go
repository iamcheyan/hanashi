package main

import (
	"testing"
	"time"
)

func TestSessionRelativeTime(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cases := map[string]string{
		"2026-12-11T11:59:30Z": "now",
		"2026-12-11T11:42:00Z": "18m",
		"2026-12-11T09:00:00Z": "3h",
		"2026-12-09T12:00:00Z": "2d",
		"":                     "",
		"not-a-time":           "",
	}
	for input, want := range cases {
		if got := sessionRelativeTime(input, now); got != want {
			t.Errorf("sessionRelativeTime(%q)=%q want %q", input, got, want)
		}
	}
}
