package main

import (
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestWaitingControlPlaneDelay(t *testing.T) {
	for _, status := range []string{"Waiting for owner R2 restore approval", "Waiting for Gate owner approval", "Join awaiting-owner", "Join expired", "Join awaiting-artifact", "Detached staged validation acknowledged"} {
		if waitingControlPlaneDelay(status) != 15*time.Minute {
			t.Fatalf("idle cadence %q", status)
		}
	}
	for _, status := range []string{"R2 download · 8/154", "R2 snapshot verified · Gate acknowledgement pending", "Recovery possession confirmed", "Join awaiting-recovery-proof", "Waiting for exact staged validation permit", "Waiting for exact successor R2 restore"} {
		if waitingControlPlaneDelay(status) != time.Minute {
			t.Fatalf("active cadence %q", status)
		}
	}
	if sourceJoinDiscoveryDelay("No pending source challenge", nil) >= 5*time.Minute || controlPlaneHeartbeatDelay >= 5*time.Minute {
		t.Fatal("fresh short Join invitation or heartbeat could expire before discovery")
	}
	if physicalCycleDelay(true, false) != 5*time.Minute || physicalCycleDelay(false, true) != 30*time.Minute || physicalCycleDelay(false, false) != 15*time.Minute {
		t.Fatal("physical schedule must distinguish published, unchanged and pending")
	}
}

func TestTwoNodePassiveRequestBudget(t *testing.T) {
	// This is a conservative source-call-graph model, not measured CF usage.
	// Even without app writes, one elected physical source may make seven
	// independently authorized status requests per full unchanged cycle.
	// Same-node liveness dedup removes the duplicate Registry checks, but
	// every provider read remains pre/post fenced.
	day := 24 * time.Hour
	physical := int(day/physicalUnchangedDelay) * 7 * 28
	heartbeats := 2 * int(day/controlPlaneHeartbeatDelay) * 2
	sourceDiscovery := int(day/controlPlaneHeartbeatDelay) * 4
	recipientJoin := int(day/idleControlPlaneDelay) * 3
	restoreDiscovery := 2 * int(day/idleControlPlaneDelay) * 20
	total := physical + heartbeats + sourceDiscovery + recipientJoin + restoreDiscovery
	if total >= 20000 {
		t.Fatalf("modeled passive budget %d, want <20000", total)
	}
	t.Logf("modeled two-node passive DO/day: %d (physical=%d heartbeat=%d source=%d recipient=%d restore=%d)", total, physical, heartbeats, sourceDiscovery, recipientJoin, restoreDiscovery)
}

func TestRebaselineAssignmentWakesIdleR2(t *testing.T) {
	a := &nodeclient.RebaselineValidationAssignment{OperationID: strings.Repeat("a", 64), ProposalSHA256: strings.Repeat("b", 64)}
	b := *a
	b.ProposalSHA256 = strings.Repeat("c", 64)
	if !rebaselineAssignmentChanged(nil, a, "", "enrolled") || !rebaselineAssignmentChanged(a, &b, "enrolled", "enrolled") || !rebaselineAssignmentChanged(a, a, "old", "new") {
		t.Fatal("new authenticated staged assignment must wake idle scheduler immediately")
	}
	if rebaselineAssignmentChanged(a, a, "enrolled", "enrolled") || rebaselineAssignmentChanged(a, nil, "enrolled", "") || rebaselineAssignmentChanged(nil, &nodeclient.RebaselineValidationAssignment{}, "", "enrolled") {
		t.Fatal("repeat, missing or malformed hint must not reset passive scheduler")
	}
}

func TestAcceptedPhysicalSyncWakeDoesNotWaitThirtyMinutes(t *testing.T) {
	now := time.Now()
	request := &nodeclient.SyncRequest{ID: "job-1", Kind: "delta", ExpiresAt: now.Add(10 * time.Minute).UnixMilli()}
	var wake physicalWakeState
	wake.observe("a", request)
	if wake.consume("b", now.Add(3*time.Minute)) {
		t.Fatal("other enrollment must not consume a wake")
	}
	if !wake.consume("a", now.Add(3*time.Minute)) {
		t.Fatal("accepted ten-minute request must wake before normal thirty-minute tick")
	}
	wake.observe("a", request)
	if wake.consume("a", now.Add(4*time.Minute)) {
		t.Fatal("same pending job must never spin")
	}
	next := *request
	next.ID = "job-2"
	wake.observe("a", &next)
	if wake.consume("a", now.Add(10*time.Minute)) {
		t.Fatal("expired wake must not activate")
	}
	wake.observe("a", nil)
	if wake.consume("a", now.Add(3*time.Minute)) {
		t.Fatal("absent or revoked wake must not activate")
	}
}
