//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A staged step keeps its sentinel and reason text; only the step is added.
func TestRebaselineStepTagKeepsReasonAndSentinel(t *testing.T) {
	pending := rebaselineAtStep("approval-read", errRebaselinePending)
	if !errors.Is(pending, errRebaselinePending) || rebaselineErrorStep(pending) != "approval-read" ||
		!strings.HasPrefix(rebaselineStopReason(pending), "rebaseline_awaiting_approval: ") {
		t.Fatalf("pending step: %q step %q", rebaselineStopReason(pending), rebaselineErrorStep(pending))
	}
	deadline := rebaselineAtStep("resume-checks", rebaselineAtStep("approval-read", context.DeadlineExceeded))
	if rebaselineErrorStep(deadline) != "approval-read" || rebaselineStopReason(deadline) != "rebaseline_stopped: context deadline exceeded" {
		t.Fatalf("inner step must win: %q %q", rebaselineErrorStep(deadline), rebaselineStopReason(deadline))
	}
	stop := rebaselineAtStep("schema-check", rebaselineStop("rebaseline_live_schema_mismatch", "synthetic"))
	if !errors.Is(stop, errRebaselineSource) || rebaselineStopReason(stop) != "rebaseline_live_schema_mismatch: synthetic" {
		t.Fatalf("stop: %q", rebaselineStopReason(stop))
	}
	if rebaselineAtStep("x", nil) != nil || rebaselineErrorStep(errRebaselineSource) != "" {
		t.Fatal("nil or untagged error")
	}
	for _, tc := range []struct {
		err  error
		soon bool
	}{
		{deadline, true},
		{context.Canceled, false},
		{rebaselineAtStep("approval-read", errRebaselineSource), false},
		{pending, false},
		{nil, false},
	} {
		if got := rebaselineRetrySoon(tc.err); got != tc.soon {
			t.Fatalf("retry soon(%v) = %t want %t", tc.err, got, tc.soon)
		}
	}
}

func TestPendingRebaselineRetriesSoonOnProgressOrTransient(t *testing.T) {
	state := t.TempDir()
	write := func(o rebaselineSupervisorObservation) {
		raw, _ := json.Marshal(o)
		if err := os.WriteFile(filepath.Join(state, rebaselineSupervisorObservationFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const started = 1000
	prev := rebaselineSupervisorObservation{CheckedAt: 900, OperationID: "op", Stage: "prepared", Step: "approval-read", Reason: "rebaseline_stopped: staged source rebaseline authorization unavailable"}
	c := newPairingController(func(k string) string {
		if k == cfgPhysicalRuntime {
			return "true"
		}
		return ""
	}, nil)
	for _, tc := range []struct {
		name string
		obs  *rebaselineSupervisorObservation
		err  error
		want time.Duration
		text string
	}{
		{"transient deadline", &rebaselineSupervisorObservation{CheckedAt: started, OperationID: "op", Stage: "prepared", Step: "approval-read", RetrySoon: true, Reason: "rebaseline_stopped: context deadline exceeded"}, errRebaselinePending, time.Minute, "(step approval-read) retrying in 1 minute"},
		{"progressed step", &rebaselineSupervisorObservation{CheckedAt: started, OperationID: "op", Stage: "prepared", Step: "staged-capture", Reason: "rebaseline_stopped: staged source rebaseline authorization unavailable"}, errRebaselinePending, time.Minute, "(step staged-capture)"},
		{"owner wait unchanged", &rebaselineSupervisorObservation{CheckedAt: started, OperationID: "op", Stage: "prepared", Step: "approval-read", Reason: prev.Reason}, errRebaselinePending, idleControlPlaneDelay, "owner or external approval"},
		{"no record, deadline", nil, context.DeadlineExceeded, time.Minute, ""},
		{"no record, finished", nil, nil, time.Minute, ""},
		{"no record, pending", nil, errRebaselinePending, idleControlPlaneDelay, "rebaseline_pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			os.Remove(filepath.Join(state, rebaselineSupervisorObservationFile))
			if tc.obs != nil {
				write(*tc.obs)
			}
			c.setPhysical("Review baseline layout", "")
			if got := c.pendingRebaselineDelay(state, started, prev, tc.err); got != tc.want {
				t.Fatalf("delay %v want %v", got, tc.want)
			}
			if _, progress := c.physicalObservation(); !strings.Contains(progress, tc.text) {
				t.Fatalf("progress %q missing %q", progress, tc.text)
			}
		})
	}
}

// Staged uploads finished in an earlier cycle are not redone for the same
// attempt and proposal; another proposal starts clean.
func TestRebaselineSourceProgressIsPerProposal(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if p := readRebaselineSourceProgress(dir, "op", "p1"); p.EnvelopesSHA256 != "" || p.CustodySHA256 != "" || p.OperationID != "op" {
		t.Fatalf("fresh progress %+v", p)
	}
	writeRebaselineSourceProgress(dir, rebaselineSourceProgress{OperationID: "op", ProposalSHA256: "p1", EnvelopesSHA256: "e", CustodySHA256: "c"})
	if p := readRebaselineSourceProgress(dir, "op", "p1"); p.EnvelopesSHA256 != "e" || p.CustodySHA256 != "c" {
		t.Fatalf("retained progress %+v", p)
	}
	if p := readRebaselineSourceProgress(dir, "op", "p2"); p.EnvelopesSHA256 != "" || p.ProposalSHA256 != "p2" {
		t.Fatalf("other proposal reused progress %+v", p)
	}
	if p := readRebaselineSourceProgress(dir, "op2", "p1"); p.CustodySHA256 != "" {
		t.Fatalf("other operation reused progress %+v", p)
	}
}

// An approval read answered with a staging state backs off 1, 2, 5, then 15
// minutes per operation, and the delay/progress carry the authority's reason.
func TestRebaselineStagingWaitBacksOff(t *testing.T) {
	for n, want := range map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 2 * time.Minute, 3: 5 * time.Minute, 4: 15 * time.Minute, 9: 15 * time.Minute} {
		if got := rebaselineStagingBackoff(n); got != want {
			t.Fatalf("backoff(%d) = %v want %v", n, got, want)
		}
	}
	state := t.TempDir()
	write := func(o rebaselineSupervisorObservation) {
		raw, _ := json.Marshal(o)
		if err := os.WriteFile(filepath.Join(state, rebaselineSupervisorObservationFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := nextRebaselineStagingWaits(state, "op"); n != 1 {
		t.Fatalf("no record = %d", n)
	}
	write(rebaselineSupervisorObservation{CheckedAt: 1, OperationID: "op", StagingWaits: 2})
	if n := nextRebaselineStagingWaits(state, "op"); n != 3 {
		t.Fatalf("same operation = %d", n)
	}
	if n := nextRebaselineStagingWaits(state, "other"); n != 1 {
		t.Fatalf("other operation = %d", n)
	}
	const started = 1000
	c := newPairingController(func(k string) string {
		if k == cfgPhysicalRuntime {
			return "true"
		}
		return ""
	}, nil)
	reason := "rebaseline_stopped: staged source rebaseline authorization unavailable: rebaseline_staging_failed:chunk:chunk_denied:stage_slot_held"
	write(rebaselineSupervisorObservation{CheckedAt: started, OperationID: "op", Stage: "prepared", Step: "approval-read",
		Reason: reason, StagingWaits: 3, RetryAfterSeconds: int64(rebaselineStagingBackoff(3) / time.Second)})
	if got := c.pendingRebaselineDelay(state, started, rebaselineSupervisorObservation{}, errRebaselinePending); got != 5*time.Minute {
		t.Fatalf("delay %v want 5m", got)
	}
	if _, progress := c.physicalObservation(); !strings.Contains(progress, "stage_slot_held (step approval-read) staging retry in 5 minutes") {
		t.Fatalf("progress %q", progress)
	}
	// A record from an earlier run never applies its backoff to this one.
	write(rebaselineSupervisorObservation{CheckedAt: started - 1, OperationID: "op", RetryAfterSeconds: 900})
	if got := c.pendingRebaselineDelay(state, started, rebaselineSupervisorObservation{}, context.DeadlineExceeded); got != time.Minute {
		t.Fatalf("stale record delay %v", got)
	}
}
