package main

import (
	"testing"
	"time"
)

// TestTheRoutineCheckpointIntervalIsNotSubMinute: every routine save rewrites the whole state
// (measured 83.6 MB at 3,343 sessions). The crash-critical decisions are saved at once by the
// agent regardless; the routine interval must stay >= 1m so a changed pass is not gigabytes of
// writes. Invariant guard, not regression coverage.
func TestTheRoutineCheckpointIntervalIsNotSubMinute(t *testing.T) {
	if captureCheckpointEvery < time.Minute {
		t.Fatalf("captureCheckpointEvery = %s, want >= 1m: each routine save rewrites the whole state", captureCheckpointEvery)
	}
}
