package main

import (
	"errors"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// Initial registration is necessary only before a recipient possession
// challenge exists. Existing exact challenges must be polled before another
// queueJoin graph traversal.
func joinRecoveryRegistrationNeeded(state string) bool {
	switch state {
	case "", "awaiting-recovery-key", "awaiting-authority":
		return true
	}
	return false
}

// Called under c.mu by the recipient bootstrap. The caller has independently
// retained the exact enrolled ticket and recovery public key. A timeout or
// absent challenge never authorizes a changed key or ticket.
func (c *pairingController) reconcileJoinRecovery(s pairingStatus, ticket string,
	status nodeclient.DatabaseJoinProgress, now time.Time,
	run func() (nodeclient.DatabaseJoinProgress, error)) (nodeclient.DatabaseJoinProgress, error) {
	if !s.Enrolled || ticket == "" || run == nil {
		return status, errors.New("join reconciliation unavailable")
	}
	scope := socketWakeScope(s)
	if c.joinReconcileScope != scope || c.joinReconcileTicket != ticket {
		c.joinReconcileScope = scope
		c.joinReconcileTicket = ticket
		c.joinReconcileNext = time.Time{}
	}
	if now.Before(c.joinReconcileNext) {
		if status.State == "" {
			// Preserve the short fallback when the previous status read had
			// no claim yet; do not imply a verified authority state.
			return status, errors.New("join claim reconciliation deferred")
		}
		return status, nil
	}
	c.joinReconcileNext = now.Add(controlPlaneHeartbeatDelay)
	return run()
}

// A wake is advisory until the same enrolled scope has completed a fresh
// signed heartbeat. Only then may the exact pending reconciliation or
// successor no-permit discovery run ahead of its bounded fallback.
func (c *pairingController) confirmJoinReconcileWake(s pairingStatus) {
	scope := socketWakeScope(s)
	if c.joinReconcileWakeScope == scope && c.lastScope == pairScope(s) {
		if c.joinReconcileScope == scope {
			c.joinReconcileNext = time.Time{}
		}
		if c.joinR2Status == "Waiting for successor possession and exact R2 approval" {
			c.joinR2Next = time.Time{}
		}
	}
	c.joinReconcileWakeScope = ""
}
