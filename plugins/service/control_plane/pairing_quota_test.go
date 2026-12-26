package main

import (
	"testing"
	"time"
)

func TestWaitingControlPlaneDelay(t *testing.T) {
	for _, status := range []string{"Waiting for owner R2 restore approval", "Waiting for Gate owner approval", "No pending source challenge", "Join awaiting-owner"} {
		if waitingControlPlaneDelay(status) != 3*time.Minute {
			t.Fatalf("idle cadence %q", status)
		}
	}
	for _, status := range []string{"R2 download · 8/154", "R2 snapshot verified · Gate acknowledgement pending", "Recovery possession confirmed"} {
		if waitingControlPlaneDelay(status) != time.Minute {
			t.Fatalf("active cadence %q", status)
		}
	}
}
