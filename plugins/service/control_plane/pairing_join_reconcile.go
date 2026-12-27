package main

import (
	"errors"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

const joinReconcileFailureLimit = 3

type joinReconcileRetryError struct {
	delay time.Duration
	cause error
}

func (e *joinReconcileRetryError) Error() string { return e.cause.Error() }
func (e *joinReconcileRetryError) Unwrap() error { return e.cause }

// Only reconciliation failures receive a shorter bounded retry. All other
// bootstrap failures keep the existing Gate quota-protecting cadence.
func joinBootstrapRetryDelay(status string, err error) time.Duration {
	var retry *joinReconcileRetryError
	if errors.As(err, &retry) {
		return retry.delay
	}
	if err != nil {
		return controlPlaneHeartbeatDelay
	}
	return waitingControlPlaneDelay(status)
}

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
		c.joinReconcileFailures = 0
	}
	if now.Before(c.joinReconcileNext) {
		if status.State == "" {
			// Preserve the short fallback when the previous status read had
			// no claim yet; do not imply a verified authority state.
			return status, errors.New("join claim reconciliation deferred")
		}
		return status, nil
	}
	result, err := run()
	if err != nil {
		// The first failed reconciliation should not burn a successful
		// three-minute window. Repeated failures back off to the original
		// cadence, rather than re-entering the authority on every poll.
		c.joinReconcileFailures = min(c.joinReconcileFailures+1, joinReconcileFailureLimit)
		delay := time.Duration(c.joinReconcileFailures) * time.Minute
		// Respect the shared Gate circuit breaker and provider Retry-After.
		// A short local retry must never bypass a longer transport cooldown.
		var limited *nodeclient.LogicalRateLimit
		if errors.As(err, &limited) && limited.RetryAfter > delay {
			delay = limited.RetryAfter
		}
		c.joinReconcileNext = now.Add(delay)
		return status, &joinReconcileRetryError{delay: delay, cause: err}
	}
	c.joinReconcileFailures = 0
	c.joinReconcileNext = now.Add(controlPlaneHeartbeatDelay)
	return result, nil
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
