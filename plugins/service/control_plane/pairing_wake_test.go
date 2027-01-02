package main

import (
	"testing"
	"time"
)

func TestSocketWakeScopeReplayAndFallback(t *testing.T) {
	c := newPairingController(func(string) string { return "" }, nil)
	s := pairingStatus{State: "/a", Fingerprint: "fingerprint", NodeID: "node", Origin: "https://gate.example", Workspace: "test"}
	scope := socketWakeScope(s)
	if c.consumeSocketWake(s) || c.wakeHeartbeatDelay(false) != 3*time.Minute {
		t.Fatal("disconnected legacy fallback changed")
	}
	now := time.Now()
	c.heartbeatNext = now.Add(time.Hour)
	c.joinNext = now.Add(time.Hour)
	if err := c.socketWake.observe(scope, 0); err != nil {
		t.Fatal(err)
	}
	if !c.consumeSocketWake(s) || !c.heartbeatNext.IsZero() || !c.joinNext.IsZero() {
		t.Fatal("initial socket snapshot did not request signed catchup")
	}
	if c.wakeHeartbeatDelay(true) != connectedWakeHeartbeatDelay {
		t.Fatal("connected idle heartbeat cadence")
	}
	c.heartbeatNext = now
	if err := c.socketWake.observe(scope, 0); err != nil {
		t.Fatal(err)
	}
	if !c.consumeSocketWake(s) || !c.heartbeatNext.Equal(now) {
		t.Fatal("duplicate revision reset due time")
	}
	if err := c.socketWake.observe(scope, 2); err != nil {
		t.Fatal(err)
	}
	if !c.consumeSocketWake(s) || !c.heartbeatNext.IsZero() {
		t.Fatal("new revision not delivered")
	}
	if c.socketWake.observe(scope, 1) == nil {
		t.Fatal("regressed revision accepted")
	}
	c.heartbeatNext = now
	c.socketWake.disconnected(scope)
	if c.consumeSocketWake(s) || !c.heartbeatNext.IsZero() {
		t.Fatal("disconnect must catch up and restore bounded fallback")
	}
	c.heartbeatNext = now
	if err := c.socketWake.observe(scope, 2); err != nil {
		t.Fatal(err)
	}
	if !c.consumeSocketWake(s) || !c.heartbeatNext.IsZero() {
		t.Fatal("reconnect snapshot must catch even unchanged revision")
	}
	s.NodeID = "other"
	if c.consumeSocketWake(s) {
		t.Fatal("different enrollment inherited wake")
	}
	c.joinStatus = "Waiting for exact staged validation permit"
	if c.wakeHeartbeatDelay(true) != controlPlaneHeartbeatDelay {
		t.Fatal("active validation heartbeat was extended")
	}
}

func TestConnectedWakeIdleCadenceAndActiveFallback(t *testing.T) {
	c := newPairingController(func(key string) string {
		if key == cfgPhysicalRuntime {
			return "true"
		}
		return ""
	}, nil)
	c.physicalStatus = "Ready"
	if c.wakeHeartbeatDelay(true) != connectedWakeHeartbeatDelay || c.wakeHeartbeatDelay(false) != 3*time.Minute {
		t.Fatal("healthy idle physical cadence must depend on authenticated socket")
	}
	for _, status := range []string{"Syncing changes", "Verifying recovery", "Review baseline layout", physicalStatusRebaseline, "Setup pending"} {
		c.physicalStatus = status
		if c.wakeHeartbeatDelay(true) != 3*time.Minute {
			t.Fatal("active physical work inherited idle heartbeat")
		}
	}
	if wakeSourceDiscoveryDelay("No pending source challenge", nil, true) != connectedWakeHeartbeatDelay ||
		wakeSourceDiscoveryDelay("No pending source challenge", nil, false) != 3*time.Minute ||
		wakeSourceDiscoveryDelay("Join awaiting-recovery-proof", nil, true) != time.Minute {
		t.Fatal("source invitation active and fallback deadlines changed")
	}
	if wakeRestoreDiscoveryDelay("Join expired", true) != 30*time.Minute ||
		wakeRestoreDiscoveryDelay("Join expired", false) != 15*time.Minute ||
		wakeRestoreDiscoveryDelay("Waiting for exact staged validation permit", true) != time.Minute {
		t.Fatal("only terminal connected restore may use longer deadline")
	}
}

func TestExactPhysicalApprovalSocketHint(t *testing.T) {
	c := newPairingController(func(key string) string {
		if key == cfgPhysicalRuntime {
			return "true"
		}
		return ""
	}, nil)
	s := pairingStatus{State: "/a", Fingerprint: "f", NodeID: "node", Origin: "https://gate.example", Workspace: "test", Enrolled: true, HeartbeatReady: true}
	scope := socketWakeScope(s)
	c.physicalStatus = "Waiting for owner"
	if err := c.socketWake.observe(scope, 1); err != nil {
		t.Fatal(err)
	}
	c.consumeSocketWake(s)
	if c.consumePhysicalSocketWake(s) {
		t.Fatal("socket alone woke physical setup without signed heartbeat")
	}
	c.lastScope = pairScope(s)
	c.confirmPhysicalSocketWake(s)
	if !c.consumePhysicalSocketWake(s) || c.consumePhysicalSocketWake(s) {
		t.Fatal("exact confirmed pending owner hint must be consumed once")
	}
	c.physicalStatus = "Ready"
	if err := c.socketWake.observe(scope, 2); err != nil {
		t.Fatal(err)
	}
	c.consumeSocketWake(s)
	c.confirmPhysicalSocketWake(s)
	if c.consumePhysicalSocketWake(s) {
		t.Fatal("generic hint must not initiate a ready database capture")
	}
}
