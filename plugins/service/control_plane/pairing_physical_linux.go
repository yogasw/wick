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

func (c *pairingController) physicalObservation() (string, string) {
	if c.cfg(cfgPhysicalRuntime) != "true" {
		return "", ""
	}
	c.physicalMu.Lock()
	defer c.physicalMu.Unlock()
	return c.physicalStatus, c.physicalProgress
}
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
		} else if !time.Now().Before(next) {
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
			ok := c.physicalServiceTick(ctx)
			close(done)
			cancel()
			if ok {
				next = time.Now().Add(time.Minute)
			} else {
				next = time.Now().Add(2 * time.Minute)
			}
		}
		<-ticker.C
	}
}
func (c *pairingController) physicalServiceTick(ctx context.Context) bool {
	c.mu.Lock()
	s := c.inspect(ctx)
	c.mu.Unlock()
	if !s.Enrolled || !s.HeartbeatReady {
		c.setPhysical("Setup required", "Pairing and protected enrollment must be available.")
		return false
	}
	run := func(op string, out io.Writer) error {
		args := []string{op, "-state", s.State, "-credential", s.Credential}
		if op == "sync-supervisor" || op == "sync-status" {
			args = append(args, "-version", s.Version)
		}
		return runNodeWithNativeBindingsMode(ctx, args, out, nil, c.roots, nil, nil, true)
	}
	heartbeat := func() {
		if ctx.Err() == nil {
			c.mu.Lock()
			defer c.mu.Unlock()
			_ = c.heartbeat(ctx, s)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.State, physicalLocalFile)); os.IsNotExist(err) {
		c.setPhysical("Preparing owner approval", "No database content is being uploaded.")
		var response bytes.Buffer
		if err = run("prepare-physical-policy", &response); err != nil {
			c.setPhysical("Setup unavailable", "Verified original backup, signed source and protected key required.")
			heartbeat()
			return false
		}
		var proposal nodeclient.PhysicalSetupStatus
		if json.Unmarshal(response.Bytes(), &proposal) != nil {
			c.setPhysical("Setup unavailable", "Proposal receipt not confirmed.")
			heartbeat()
			return false
		}
		if proposal.Status != "approved" {
			status := "Waiting for owner"
			if proposal.Status == "prepared" {
				status = "Approval finalizing"
			}
			c.setPhysical(status, "Approve the exact physical backup scope in Gate Devices. No repeat pairing.")
			heartbeat()
			return true
		}
		c.setPhysical("Applying approved key", "Fetching the exact signed recovery scope.")
		if err = run("fetch-physical-policy", io.Discard); err != nil {
			c.setPhysical("Setup pending", "Approved provisioning or encrypted key receipt is not confirmed.")
			heartbeat()
			return false
		}
	} else if err != nil {
		c.setPhysical("Setup unavailable", "Protected provisioning cannot be read.")
		heartbeat()
		return false
	}
	if pending, e := rebaselineSourcePending(s.State); e != nil || pending {
		c.setPhysical("Review baseline layout", "Exact staged baseline operation retained. Waiting for approval, detached validation or activation.")
		if e == nil {
			_ = run("sync-supervisor", physicalProgressSink{c})
		}
		heartbeat()
		return false
	}
	// Read-only status independently revalidates current policy and recovery
	// marker. If incomplete, setup may reconcile the same exact root only.
	if err := run("sync-status", io.Discard); err != nil {
		c.setPhysical("Verifying recovery", "Read-only detached recovery from private R2. Live database unchanged.")
		if err = run("physical-sync-setup", physicalProgressSink{c}); err != nil {
			if ctx.Err() != nil && !c.physicalManagesHeartbeat() {
				c.setPhysical("", "")
				return false
			}
			stage := snapshotstream.RecoveryStage(err)
			if stage == "" {
				stage = "unverified"
			}
			// The existing service log ring and admin progress are owner-only.
			// Never forward underlying errors, keys, paths or receipt contents.
			fmt.Fprintf(os.Stderr, "control_plane physical recovery paused stage=%s\n", stage)
			c.setPhysical("Sync paused", "Recovery paused at "+stage+". No full upload fallback.")
			heartbeat()
			return false
		}
	}
	c.setPhysical("Syncing changes", "Capturing changed pages and verifying signed receipt.")
	if err := run("sync-supervisor", physicalProgressSink{c}); err != nil {
		if errors.Is(err, errRebaselinePending) {
			c.setPhysical("Review baseline layout", "Exact staged baseline operation retained. Waiting for signed approval or detached validation.")
			heartbeat()
			return false
		}
		if errors.Is(err, sqlitepages.ErrVerifiedSchemaDrift) {
			c.setPhysical("Review baseline layout", "Verified database schema changed. Signed baseline approval required; no upload.")
			heartbeat()
			return false
		}
		if errors.Is(err, sqlitepages.ErrDeltaBudget) {
			c.setPhysical("Review baseline layout", "Changed-page budget exceeded. No full snapshot was uploaded.")
			heartbeat()
			return false
		}
		c.setPhysical("Sync paused", "Current authorization, changed-page budget or receipt requires attention. Exact retry retained.")
		heartbeat()
		return false
	}
	c.setPhysical("Ready", "Cycle verified. Check receipt history to confirm a new incremental upload.")
	// Physical mode manages heartbeat itself. Report the new state on a fresh
	// authenticated heartbeat rather than leaving the owner with an old state.
	c.mu.Lock()
	if err := c.heartbeat(ctx, s); err != nil {
		c.lastScope = ""
		c.lastHeartbeat = ""
	}
	c.mu.Unlock()
	return true
}

// Only bounded, fixed-format progress strings from this in-process runtime
// may appear in the Admin page. Raw errors, paths and proposals never do.
type physicalProgressSink struct{ controller *pairingController }

func (w physicalProgressSink) Write(p []byte) (int, error) {
	const prefix = "Recovery baseline "
	line := strings.TrimSpace(string(p))
	if strings.HasPrefix(line, prefix) && len(line) <= 120 {
		status, _ := w.controller.physicalObservation()
		w.controller.setPhysical(status, line)
	}
	return len(p), nil
}
