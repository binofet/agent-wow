package main

import (
	"testing"
	"time"
)

func TestWorldportWaitScalesForALoadedMachine(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"": 105 * time.Second, "1": 35 * time.Second, "4": 140 * time.Second,
		"0.5": 105 * time.Second, "21": 105 * time.Second, "fast": 105 * time.Second,
	} {
		if got := worldportWait(func(string) string { return value }); got != want {
			t.Fatalf("WB_OBSERVER_LOAD_WAIT_SCALE=%q: %v, want %v", value, got, want)
		}
	}
}
