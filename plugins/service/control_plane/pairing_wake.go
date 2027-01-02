package main

import (
	"errors"
	"sync"
	"time"
)

// socketWakeState is only a coalesced transport hint. It never supplies
// enrolled identity, a permit, or the evidence required by signed operations.
type socketWakeState struct {
	mu        sync.Mutex
	scope     string
	revision  uint64
	known     bool
	connected bool
	pending   bool
}

func (w *socketWakeState) observe(scope string, revision uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.scope != scope {
		w.scope, w.known, w.connected, w.pending = scope, false, false, false
	}
	if w.known && revision < w.revision {
		return errors.New("wake revision regressed")
	}
	if !w.connected || !w.known || revision > w.revision {
		w.pending = true
	}
	w.revision, w.known, w.connected = revision, true, true
	return nil
}

func (w *socketWakeState) disconnected(scope string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.scope == scope && w.connected {
		w.connected = false
		// A dropped connection may have lost a hint just before closure.
		w.pending = true
	}
}

func (w *socketWakeState) consume(scope string) (connected, pending bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.scope != scope {
		return false, false
	}
	pending, w.pending = w.pending, false
	return w.connected, pending
}

func (w *socketWakeState) isConnected(scope string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scope == scope && w.connected
}

func socketWakeScope(s pairingStatus) string {
	return pairScope(s) + "\x00" + s.Origin + "\x00" + s.Workspace
}

const connectedWakeHeartbeatDelay = 15 * time.Minute

func (c *pairingController) consumeSocketWake(s pairingStatus) bool {
	connected, pending := c.socketWake.consume(socketWakeScope(s))
	if pending {
		// Always use the existing signed heartbeat to retrieve any current
		// assignment. Discovery is read-only until its independent evidence
		// verifies. Do not clear the separate transport circuit breaker.
		c.heartbeatNext = time.Time{}
		c.joinNext = time.Time{}
		c.joinReconcileWakeScope = socketWakeScope(s)
		c.signalBackupV2Wake() // owner Backup now / Check status request, if any
		if s.Enrolled && c.physicalDiscoveryNeeded() {
			c.physicalSocketPending = socketWakeScope(s)
		}
		if c.mappingFailures == 0 && c.mappingStatus != "Owner mapping installed" {
			c.mappingNext = time.Time{}
		}
		if waitingControlPlaneDelay(c.joinR2Status) == idleControlPlaneDelay {
			c.joinR2Next = time.Time{}
		}
	}
	return connected
}

func (c *pairingController) wakeHeartbeatDelay(connected bool) time.Duration {
	if !connected || c.rebaselineAssignment != nil ||
		(!c.physicalWake.consumed && c.physicalWake.id != "") ||
		c.mappingStatus == "Owner mapping installed" {
		return controlPlaneHeartbeatDelay
	}
	for _, status := range []string{c.joinStatus, c.joinR2Status} {
		if status != "" && waitingControlPlaneDelay(status) != idleControlPlaneDelay {
			return controlPlaneHeartbeatDelay
		}
	}
	physical, _ := c.physicalObservation()
	if physical != "Ready" && (physical != "" || c.physicalManagesHeartbeat()) {
		return controlPlaneHeartbeatDelay
	}
	return connectedWakeHeartbeatDelay
}

// Retain the original short source interval unless a proven live wake socket
// is attached and the source has no pending invitation.
func wakeSourceDiscoveryDelay(status string, err error, connected bool) time.Duration {
	if connected && err == nil && status == "No pending source challenge" {
		return connectedWakeHeartbeatDelay
	}
	return sourceJoinDiscoveryDelay(status, err)
}

// Only terminal or already verified restore metadata gets the longer idle
// interval. New permits, staged validation and acknowledgements remain fast.
func wakeRestoreDiscoveryDelay(status string, connected bool) time.Duration {
	if connected {
		switch status {
		case "Join expired", "Detached staged validation acknowledged",
			"R2 snapshot verified · preparing approved portable sync",
			"Successor R2 snapshot verified · select protected epoch 2 mapping trust",
			"Successor R2 preview verified · select protected epoch 2 mapping trust":
			return 30 * time.Minute
		}
	}
	return waitingControlPlaneDelay(status)
}

// A generic revision can resume an already-pending owner setup, but cannot
// initiate a ready physical database cycle. Accepted sync jobs retain their
// separate signed SyncWake identity and expiry.
func (c *pairingController) physicalDiscoveryNeeded() bool {
	status, _ := c.physicalObservation()
	switch status {
	case "Waiting for owner", "Approval finalizing", "Setup pending", "Review baseline layout", physicalStatusRebaseline:
		return true
	default:
		return false
	}
}

func (c *pairingController) confirmPhysicalSocketWake(s pairingStatus) {
	scope := socketWakeScope(s)
	if c.physicalSocketPending == scope && c.lastScope == pairScope(s) {
		c.physicalSocketWake = scope
	}
	c.physicalSocketPending = ""
}

// Called under the existing controller mutex after inspecting the local
// enrolled scope. A coalesced hint is consumed once, never as permission.
func (c *pairingController) consumePhysicalSocketWake(s pairingStatus) bool {
	if c.physicalSocketWake == "" {
		return false
	}
	scope := c.physicalSocketWake
	c.physicalSocketWake = ""
	return s.Enrolled && s.HeartbeatReady && scope == socketWakeScope(s) &&
		c.lastScope == pairScope(s) && c.physicalDiscoveryNeeded()
}
