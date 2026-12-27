package main

import (
	"errors"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestJoinReconcileBoundedAbsentChallengeAndVerifiedWake(t *testing.T) {
	c := newPairingController(func(string) string { return "" }, nil)
	s := pairingStatus{State: "state", Fingerprint: "fingerprint", NodeID: "recipient", Origin: "https://gate.invalid", Workspace: "workspace", Enrolled: true, HeartbeatReady: true}
	now := time.Unix(1780000000, 0)
	status := nodeclient.DatabaseJoinProgress{State: "awaiting-recovery-proof"}
	calls := 0
	run := func() (nodeclient.DatabaseJoinProgress, error) { calls++; return status, nil }
	if joinRecoveryRegistrationNeeded(status.State) {
		t.Fatal("existing challenge forces full queue before poll")
	}
	// Thirty one-minute metadata/possession polls with no permit/challenge
	// may reconcile only ten times, retaining the five-minute challenge TTL.
	for i := 0; i < 30; i++ {
		if _, e := c.reconcileJoinRecovery(s, "ticket", status, now.Add(time.Duration(i)*time.Minute), run); e != nil {
			t.Fatal(e)
		}
	}
	if calls != 10 {
		t.Fatalf("30 absent challenge polls: %d authority reconciliations, want 10", calls)
	}
	t.Logf("30 one-minute absent-challenge polls: %d full same-key queue traversals (previously 30)", calls)
	next := now.Add(29*time.Minute + 30*time.Second)
	c.joinReconcileWakeScope = socketWakeScope(s)
	c.lastScope = "wrong"
	c.confirmJoinReconcileWake(s)
	if _, e := c.reconcileJoinRecovery(s, "ticket", status, next, run); e != nil || calls != 10 {
		t.Fatal("unverified wake reset retry")
	}
	c.joinReconcileWakeScope = socketWakeScope(s)
	c.lastScope = pairScope(s)
	c.joinR2Status = "Waiting for successor possession and exact R2 approval"
	c.joinR2Next = now.Add(time.Hour)
	c.confirmJoinReconcileWake(s)
	if !c.joinR2Next.IsZero() {
		t.Fatal("verified wake did not resume no-permit discovery")
	}
	if _, e := c.reconcileJoinRecovery(s, "ticket", status, next, run); e != nil || calls != 11 {
		t.Fatal("verified scoped wake failed")
	}
	if _, e := c.reconcileJoinRecovery(s, "other-ticket", status, next, run); e != nil || calls != 12 {
		t.Fatal("new exact ticket inherited retry")
	}
	if waitingControlPlaneDelay("Join awaiting-recovery-proof") != time.Minute ||
		waitingControlPlaneDelay("Waiting for recipient recovery envelope") != time.Minute ||
		waitingControlPlaneDelay("Waiting for successor possession and exact R2 approval") != 3*time.Minute ||
		waitingControlPlaneDelay("Waiting for owner R2 restore approval") != idleControlPlaneDelay {
		t.Fatal("active or idle discovery cadence changed")
	}
}

func TestJoinRecoveryInitialRegistrationAndPossessionPolling(t *testing.T) {
	for _, state := range []string{"", "awaiting-recovery-key", "awaiting-authority"} {
		if !joinRecoveryRegistrationNeeded(state) {
			t.Fatal("initial claim suppressed", state)
		}
	}
	for _, state := range []string{"awaiting-recovery-proof", "awaiting-artifact", "expired"} {
		if joinRecoveryRegistrationNeeded(state) {
			t.Fatal("redundant queue on status", state)
		}
	}
}

func TestJoinReconcileFailureBackoffAndScope(t *testing.T) {
	c := newPairingController(func(string) string { return "" }, nil)
	s := pairingStatus{State: "state", Fingerprint: "fingerprint", NodeID: "recipient", Origin: "https://gate.invalid", Workspace: "workspace", Enrolled: true, HeartbeatReady: true}
	now := time.Unix(1780000000, 0)
	status := nodeclient.DatabaseJoinProgress{State: "awaiting-recovery-proof"}
	calls := 0
	transient := errors.New("synthetic network failure")
	fail := func() (nodeclient.DatabaseJoinProgress, error) {
		calls++
		return nodeclient.DatabaseJoinProgress{}, transient
	}
	succeed := func() (nodeclient.DatabaseJoinProgress, error) {
		calls++
		return status, nil
	}
	for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute, 3 * time.Minute} {
		before := calls
		got, err := c.reconcileJoinRecovery(s, "ticket", status, now, fail)
		if !errors.Is(err, transient) || got.State != status.State || calls != before+1 {
			t.Fatal("failure lost the last independently read state or original error", got, err)
		}
		if c.joinReconcileNext != now.Add(want) || joinBootstrapRetryDelay("Waiting for Gate join authorization", err) != want {
			t.Fatalf("failure deadline/caller delay: got %v/%v want %v", c.joinReconcileNext.Sub(now), joinBootstrapRetryDelay("", err), want)
		}
		// Metadata/possession polling must not consume a second full queue
		// traversal during the explicit failure backoff.
		if _, err := c.reconcileJoinRecovery(s, "ticket", status, now.Add(want-time.Second), fail); err != nil || calls != before+1 {
			t.Fatal("failure retry hot-looped", err, calls)
		}
		now = now.Add(want)
	}
	// A successful reconciliation resets the error streak but retains the
	// full three-minute successful registration window.
	if _, err := c.reconcileJoinRecovery(s, "ticket", status, now, succeed); err != nil || c.joinReconcileFailures != 0 || c.joinReconcileNext != now.Add(controlPlaneHeartbeatDelay) {
		t.Fatal("success did not restore normal cadence", err)
	}
	c.joinReconcileWakeScope = socketWakeScope(s)
	c.lastScope = "unverified"
	c.confirmJoinReconcileWake(s)
	before := calls
	if _, err := c.reconcileJoinRecovery(s, "ticket", status, now, fail); err != nil || calls != before {
		t.Fatal("unverified wake bypassed successful window")
	}
	c.joinReconcileWakeScope = socketWakeScope(s)
	c.lastScope = pairScope(s)
	c.confirmJoinReconcileWake(s)
	if _, err := c.reconcileJoinRecovery(s, "ticket", status, now, fail); !errors.Is(err, transient) || c.joinReconcileFailures != 1 {
		t.Fatal("verified wake did not permit bounded retry", err)
	}
	// A verified wake resets the timer, not the failure streak. A changed
	// exact ticket or enrolled scope resets both.
	c.joinReconcileWakeScope = socketWakeScope(s)
	c.confirmJoinReconcileWake(s)
	if _, err := c.reconcileJoinRecovery(s, "ticket", status, now, fail); joinBootstrapRetryDelay("", err) != 2*time.Minute {
		t.Fatal("verified wake reset failure streak", err)
	}
	if _, err := c.reconcileJoinRecovery(s, "other-ticket", status, now, fail); joinBootstrapRetryDelay("", err) != time.Minute {
		t.Fatal("new exact ticket inherited failure streak", err)
	}
	s.NodeID = "other-recipient"
	if _, err := c.reconcileJoinRecovery(s, "other-ticket", status, now, fail); joinBootstrapRetryDelay("", err) != time.Minute {
		t.Fatal("changed enrolled scope inherited failure streak", err)
	}
	limited := &nodeclient.LogicalRateLimit{RetryAfter: 8 * time.Minute}
	if _, err := c.reconcileJoinRecovery(s, "rate-limited-ticket", status, now, func() (nodeclient.DatabaseJoinProgress, error) {
		return nodeclient.DatabaseJoinProgress{}, limited
	}); joinBootstrapRetryDelay("", err) != limited.RetryAfter || c.joinReconcileNext != now.Add(limited.RetryAfter) {
		t.Fatal("provider Retry-After shortened", err)
	}
	if joinBootstrapRetryDelay("", transient) != controlPlaneHeartbeatDelay || joinBootstrapRetryDelay("Join awaiting-recovery-proof", nil) != time.Minute {
		t.Fatal("unrelated bootstrap errors or possession cadence changed")
	}
}
