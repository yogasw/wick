//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func (c *pairingController) setPhysical(status, progress string) {
	c.physicalMu.Lock()
	defer c.physicalMu.Unlock()
	c.physicalStatus, c.physicalProgress = status, progress
}
func (c *pairingController) physicalManagesHeartbeat() bool {
	return os.Geteuid() == 0 && c.cfg(cfgPhysicalRuntime) == "true"
}

// Physical setup is explicitly opt-in; the device proposes only public
// metadata and polls an independent owner passkey result. Long private
// recovery checks never hold the dashboard mutex. The existing device lock
// serializes all enrolled proof sequence and physical capture operations.
func (c *pairingController) supervisePhysical() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	next := time.Time{}
	for {
		if c.cfg(cfgPhysicalRuntime) != "true" {
			c.setPhysical("", "")
			next = time.Time{}
		} else if !c.physicalManagesHeartbeat() {
			c.setPhysical("Unavailable", "Protected native root custody is required.")
		} else if c.physicalWakeDue() || !time.Now().Before(next) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			done := make(chan struct{})
			go func() {
				check := time.NewTicker(2 * time.Second)
				defer check.Stop()
				for {
					select {
					case <-done:
						return
					case <-check.C:
						if !c.physicalManagesHeartbeat() {
							cancel()
							return
						}
					}
				}
			}()
			delay := c.physicalServiceTick(ctx)
			close(done)
			cancel()
			next = time.Now().Add(delay)
		}
		<-ticker.C
	}
}

func (c *pairingController) physicalWakeDue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := &c.physicalWake
	signed := !w.consumed && w.id != "" && time.Now().UnixMilli() < w.expiresAt && c.lastScope == w.scope
	if !signed && c.physicalSocketWake == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s := c.inspect(ctx)
	if s.Busy {
		return false
	}
	advisory := c.consumePhysicalSocketWake(s)
	return s.Enrolled && s.HeartbeatReady && (signed && w.consume(pairScope(s), time.Now()) || advisory)
}

// A readiness failure is distinct from an ambiguous capture/publication
// error. Only the former may reconcile the same protected root via setup.
var errPhysicalPreflight = errors.New("physical incremental preflight not verified")

func (c *pairingController) physicalServiceTick(ctx context.Context) time.Duration {
	c.mu.Lock()
	s := c.inspect(ctx)
	c.heartbeatIfDue(ctx, s, time.Now())
	c.mu.Unlock()
	if !s.Enrolled || !s.HeartbeatReady {
		c.setPhysical("Setup required", "Pairing and protected enrollment must be available.")
		return idleControlPlaneDelay
	}
	run := func(op string, out io.Writer) error {
		args := []string{op, "-state", s.State, "-credential", s.Credential}
		if op == "sync-supervisor" || op == "sync-status" {
			args = append(args, "-version", s.Version)
		}
		return runNodeWithNativeBindingsMode(ctx, args, out, nil, c.roots, nil, nil, true)
	}

	if _, err := os.Lstat(filepath.Join(s.State, physicalLocalFile)); os.IsNotExist(err) {
		c.setPhysical("Preparing owner approval", "No database content is being uploaded.")
		var response bytes.Buffer
		if err = run("prepare-physical-policy", &response); err != nil {
			c.setPhysical("Setup unavailable", "Verified original backup, signed source and protected key required.")
			return idleControlPlaneDelay
		}
		var proposal nodeclient.PhysicalSetupStatus
		if json.Unmarshal(response.Bytes(), &proposal) != nil {
			c.setPhysical("Setup unavailable", "Proposal receipt not confirmed.")
			return idleControlPlaneDelay
		}
		if proposal.Status != "approved" {
			status := "Waiting for owner"
			if proposal.Status == "prepared" {
				status = "Approval finalizing"
			}
			c.setPhysical(status, "Approve the exact physical backup scope in Gate Devices. No repeat pairing.")
			return idleControlPlaneDelay
		}
		c.setPhysical("Applying approved key", "Fetching the exact signed recovery scope.")
		if err = run("fetch-physical-policy", io.Discard); err != nil {
			c.setPhysical("Setup pending", "Approved provisioning or encrypted key receipt is not confirmed.")
			return idleControlPlaneDelay
		}
	} else if err != nil {
		c.setPhysical("Setup unavailable", "Protected provisioning cannot be read.")
		return idleControlPlaneDelay
	}
	if pending, e := rebaselineSourcePending(s.State); e != nil || pending {
		c.setPhysical("Review baseline layout", "Exact staged baseline operation retained. Waiting for approval, detached validation or activation.")
		if e == nil {
			active := false
			_ = run("sync-supervisor", physicalProgressSink{controller: c, active: &active})
			if active {
				return time.Minute
			}
		}
		return idleControlPlaneDelay
	}
	// The supervisor itself revalidates the exact signed root and recovery
	// marker before capture. Do not make a second independent full status
	// request immediately before it. Only an explicit preflight failure can
	// enter the original same-root setup/recovery path.
	c.setPhysical("Syncing changes", "Capturing changed pages and verifying signed receipt.")
	idle := false
	err := run("sync-supervisor", physicalProgressSink{controller: c, idle: &idle})
	if errors.Is(err, errPhysicalPreflight) {
		c.setPhysical("Verifying recovery", "Read-only detached recovery from private R2. Live database unchanged.")
		if setupErr := run("physical-sync-setup", physicalProgressSink{controller: c}); setupErr != nil {
			if ctx.Err() != nil && !c.physicalManagesHeartbeat() {
				c.setPhysical("", "")
				return idleControlPlaneDelay
			}
			stage := snapshotstream.RecoveryStage(setupErr)
			if stage == "" {
				stage = "unverified"
			}
			fmt.Fprintf(os.Stderr, "control_plane physical recovery paused stage=%s\n", stage)
			c.setPhysical("Sync paused", "Recovery paused at "+stage+". No full upload fallback.")
			return idleControlPlaneDelay
		}
		idle = false
		err = run("sync-supervisor", physicalProgressSink{controller: c, idle: &idle})
	}
	if err != nil {
		if errors.Is(err, errRebaselinePending) {
			c.setPhysical("Review baseline layout", "Exact staged baseline operation retained. Waiting for signed approval or detached validation.")
			return idleControlPlaneDelay
		}
		if errors.Is(err, sqlitepages.ErrVerifiedSchemaDrift) {
			c.setPhysical("Review baseline layout", "Verified database schema changed. Signed baseline approval required; no upload.")
			return idleControlPlaneDelay
		}
		if errors.Is(err, sqlitepages.ErrDeltaBudget) {
			c.setPhysical("Review baseline layout", "Changed-page budget exceeded. No full snapshot was uploaded.")
			return idleControlPlaneDelay
		}
		c.setPhysical("Sync paused", "Current authorization, changed-page budget or receipt requires attention. Exact retry retained.")
		return idleControlPlaneDelay
	}
	c.setPhysical("Ready", "Cycle verified. Check receipt history to confirm a new incremental upload.")
	return physicalCycleDelay(!idle, idle)
}

// Only bounded, fixed-format progress strings from this in-process runtime
// may appear in the Admin page. Raw errors, paths and proposals never do.
type physicalProgressSink struct {
	controller *pairingController
	idle       *bool
	active     *bool
}

func (w physicalProgressSink) Write(p []byte) (int, error) {
	const prefix = "Recovery baseline "
	line := strings.TrimSpace(string(p))
	if w.active != nil && line == "Native rebaseline approval verified." {
		*w.active = true
	}
	if w.idle != nil && line == "Native physical incremental cycle up to date." {
		*w.idle = true
	}
	if (strings.HasPrefix(line, prefix) && len(line) <= 120) ||
		(strings.HasPrefix(line, rebaselineProposalAckProgressPrefix) &&
			rebaselineProposalAckProgress(strings.TrimPrefix(line, rebaselineProposalAckProgressPrefix))) {
		status, _ := w.controller.physicalObservation()
		w.controller.setPhysical(status, line)
	}
	return len(p), nil
}
