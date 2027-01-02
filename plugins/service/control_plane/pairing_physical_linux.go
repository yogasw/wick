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
	return os.Geteuid() == 0 && c.cfg(cfgPhysicalRuntime) == "true" && !c.legacySyncOff()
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
		} else if c.legacySyncOff() {
			c.setPhysical("Off", "Old physical/rebaseline sync switched off (legacy_sync_loop is not true); backup v2 is used instead.")
			next = time.Time{}
		} else if !c.physicalManagesHeartbeat() {
			c.setPhysical("Unavailable", "Protected native root custody is required.")
		} else if woken := c.physicalWakeDue(); woken || !time.Now().Before(next) {
			c.physicalWoken = woken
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
	// Every exit records the loop's own status for rebaseline-status, so a
	// stop before the supervisor runs is never reported as "no observation".
	reachedSupervisor := false
	defer func() { c.recordPhysicalLoop(s.State, reachedSupervisor) }()
	if reason := physicalSetupBlocker(s); reason != "" {
		// Usually transient (host API not answering at startup, device lock
		// held by another protected operation): retry soon, not in 15 min.
		c.setPhysical("Setup required", reason)
		return time.Minute
	}
	run := func(op string, out io.Writer) error {
		args := []string{op, "-state", s.State, "-credential", s.Credential}
		if op == "sync-supervisor" || op == "sync-status" {
			args = append(args, "-version", s.Version)
		}
		return runNodeWithNativeBindingsMode(ctx, args, out, nil, c.roots, nil, true)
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
		c.setPhysical(physicalStatusRebaseline, "Exact staged baseline operation retained. Waiting for approval, detached validation or activation.")
		if e != nil {
			c.setPhysical(physicalStatusRebaseline, "Blocking: rebaseline_pending_unreadable: staged baseline state cannot be read.")
			return idleControlPlaneDelay
		}
		active := false
		prev, _ := readRebaselineObservation(s.State)
		started := time.Now().Unix()
		reachedSupervisor = true
		err := run("sync-supervisor", physicalProgressSink{controller: c, active: &active})
		if active {
			return time.Minute
		}
		return c.pendingRebaselineDelay(s.State, started, prev, err)
	}
	// The supervisor itself revalidates the exact signed root and recovery
	// marker before capture. Do not make a second independent full status
	// request immediately before it. Only an explicit preflight failure can
	// enter the original same-root setup/recovery path.
	// Nothing written locally since the last successful cycle and no Gate
	// wake: skip the whole cycle (zero Gate/Durable Object calls) and look
	// again in a minute with a local stat only.
	woken := c.physicalWoken
	c.physicalWoken = false
	if !woken && physicalSourceUnchanged(s.State, time.Now()) {
		c.setPhysical("Ready", "No local database change since the last verified cycle; sync skipped.")
		return time.Minute
	}
	clearPhysicalSourceFingerprint(s.State)
	c.setPhysical("Syncing changes", "Capturing changed pages and verifying signed receipt.")
	reachedSupervisor = true
	prev, _ := readRebaselineObservation(s.State)
	started := time.Now().Unix()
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
			recordPhysicalLoopCause(s.State, stage, setupErr)
			c.setPhysical("Sync paused", "Recovery paused at "+stage+". No full upload fallback.")
			return idleControlPlaneDelay
		}
		idle = false
		err = run("sync-supervisor", physicalProgressSink{controller: c, idle: &idle})
	}
	if err != nil {
		if errors.Is(err, errRebaselinePending) {
			c.setPhysical(physicalStatusRebaseline, "Exact staged baseline operation retained. Waiting for signed approval or detached validation.")
			return c.pendingRebaselineDelay(s.State, started, prev, err)
		}
		if errors.Is(err, sqlitepages.ErrVerifiedSchemaDrift) {
			c.setPhysical("Review baseline layout", "Verified database schema changed. Signed baseline approval required; no upload.")
			return idleControlPlaneDelay
		}
		if errors.Is(err, errActiveBaselineBehind) {
			fmt.Fprintf(os.Stderr, "control_plane physical sync paused: %s\n", boundedReason(err.Error()))
			recordPhysicalLoopCause(s.State, "active-baseline-behind", err)
			c.setPhysical(physicalStatusActiveBehind, "Blocking: rebaseline_active_base_behind: live database moved past the activated baseline beyond the changed-page budget. No full upload; new signed physical baseline required.")
			return idleControlPlaneDelay
		}
		if errors.Is(err, sqlitepages.ErrDeltaBudget) {
			c.setPhysical("Review baseline layout", "Changed-page budget exceeded. No full snapshot was uploaded.")
			return idleControlPlaneDelay
		}
		reason := err.Error()
		if len(reason) > 240 {
			reason = reason[:240]
		}
		fmt.Fprintf(os.Stderr, "control_plane physical sync paused: %s\n", reason)
		recordPhysicalLoopCause(s.State, snapshotstream.RecoveryStage(err), err)
		c.setPhysical("Sync paused", "Sync cycle stopped: "+reason+". Exact retry retained.")
		return idleControlPlaneDelay
	}
	c.setPhysical("Ready", "Cycle verified. Check receipt history to confirm a new incremental upload.")
	return physicalCycleDelay(!idle, idle)
}

// physicalStatusRebaseline is a staged rebaseline operation moving through
// owner approval, staging, detached validation and activation. It is not a
// layout problem: "Review baseline layout" stays reserved for a verified
// schema drift or an exceeded changed-page budget, which need a new baseline.
const physicalStatusRebaseline = "Rebaseline in progress"

// physicalSetupBlocker names exactly which readiness fact is missing. It never
// depends on provisioning bundles: enrollment and the host version only.
func physicalSetupBlocker(s pairingStatus) string {
	switch {
	case s.Busy:
		return "Device lock held by another protected operation. Retrying in 1 minute."
	case !s.Enrolled:
		return "Enrollment not verified: " + s.Detail + " Retrying in 1 minute."
	case !s.HeartbeatReady:
		return "Host Wick version unavailable (host API did not answer or no pair version configured). Retrying in 1 minute."
	}
	return ""
}

const physicalLoopObservationFile = "physical-loop-observation.json"

// physicalLoopObservation is diagnostic only, like the supervisor record:
// never read back by any authorization path.
type physicalLoopObservation struct {
	CheckedAt         int64  `json:"checkedAt"`
	Status            string `json:"status"`
	Progress          string `json:"progress,omitempty"`
	ReachedSupervisor bool   `json:"reachedSupervisor"`
}

func (c *pairingController) recordPhysicalLoop(state string, reached bool) {
	if state == "" {
		return
	}
	status, progress := c.physicalObservation()
	raw, err := json.Marshal(physicalLoopObservation{CheckedAt: time.Now().Unix(), Status: status, Progress: progress, ReachedSupervisor: reached})
	if err != nil {
		return
	}
	dir, err := openNodeStateDirectory(state)
	if err != nil {
		return
	}
	defer dir.Close()
	if err = replacePhysicalMetadata(dir, physicalLoopObservationFile, raw); err != nil {
		fmt.Fprintf(os.Stderr, "control_plane physical loop observation not recorded: %v\n", err)
	}
}

// pendingRebaselineDelay: while a rebaseline is pending, retry in one minute
// when this run moved the attempt forward (operation, stage or step changed),
// stopped on a transient error (deadline, network, rate limit) or finished.
// Only a repeated stop at the same step waiting on the owner or an external
// authority keeps the idle cadence.
func (c *pairingController) pendingRebaselineDelay(state string, started int64, prev rebaselineSupervisorObservation, err error) time.Duration {
	reason, soon := physicalSupervisorOutcome(state, started, prev, err)
	if obs, e := readRebaselineObservation(state); e == nil && obs.CheckedAt >= started && obs.RetryAfterSeconds > 0 {
		// The authority is staging (or its last staging round failed):
		// back off 1, 2, 5, then 15 minutes instead of every minute.
		wait := time.Duration(min(obs.RetryAfterSeconds, int64(idleControlPlaneDelay/time.Second))) * time.Second
		if reason != "" {
			c.setPhysical(physicalStatusRebaseline, boundedReason("Blocking: "+reason)+
				fmt.Sprintf(" staging retry in %d minutes.", max(1, int(wait/time.Minute))))
		}
		return wait
	}
	if reason != "" {
		retry := "next check in 15 minutes (owner or external approval)"
		if soon {
			retry = "retrying in 1 minute"
		}
		c.setPhysical(physicalStatusRebaseline, boundedReason("Blocking: "+reason)+" "+retry+".")
	}
	if soon {
		return time.Minute
	}
	return idleControlPlaneDelay
}

// physicalSupervisorOutcome: bounded reason (with the step it stopped at) and
// whether the loop should come back in one minute.
func physicalSupervisorOutcome(state string, started int64, prev rebaselineSupervisorObservation, err error) (string, bool) {
	reason := physicalSupervisorReason(state, started, err)
	obs, e := readRebaselineObservation(state)
	if e != nil || obs.CheckedAt < started {
		// No record from this run: a clean run (activation finished) or a
		// run cut by its deadline comes back soon; anything else waits.
		return reason, err == nil || errors.Is(err, context.DeadlineExceeded)
	}
	if obs.Step != "" && reason != "" {
		reason += " (step " + obs.Step + ")"
	}
	progressed := prev.CheckedAt == 0 || obs.OperationID != prev.OperationID || obs.Stage != prev.Stage || obs.Step != prev.Step
	return reason, obs.RetrySoon || progressed
}

// physicalSupervisorReason: the supervisor's own record from this run when
// present, else the bounded code of why the run did not reach it.
func physicalSupervisorReason(state string, started int64, err error) string {
	if obs, e := readRebaselineObservation(state); e == nil && obs.CheckedAt >= started && obs.Reason != "" {
		return boundedReason(obs.Reason)
	}
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errNodeStateBusy):
		return "device_lock_busy: another protected operation holds the device lock"
	case errors.Is(err, errSyncBindings):
		return "sync_bindings_unavailable: physical sync is not provisioned for this runtime"
	case errors.Is(err, errRebaselinePending):
		return "rebaseline_pending: supervisor stopped without recording a reason"
	}
	return "supervisor_run_failed: " + boundedReason(reasonCode(err))
}

func boundedReason(r string) string {
	if len(r) > 200 {
		return r[:200] + "..."
	}
	return r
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

// recordPhysicalLoopCause keeps the underlying cause of a paused cycle in a
// root-only local file. Stage labels stay the only thing shown in status
// surfaces; operators read this file to see which check failed.
func recordPhysicalLoopCause(state, stage string, err error) {
	if state == "" || err == nil {
		return
	}
	cause := err
	if inner := errors.Unwrap(err); inner != nil {
		cause = inner
	}
	msg := cause.Error()
	if len(msg) > 600 {
		msg = msg[:600]
	}
	raw, e := json.Marshal(map[string]any{"at": time.Now().UTC().Format(time.RFC3339), "stage": stage, "cause": msg})
	if e != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(state, "physical-loop-cause.json"), raw, 0o600)
}
