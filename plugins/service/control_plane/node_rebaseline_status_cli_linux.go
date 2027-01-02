//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var rebaselineAttemptDir = regexp.MustCompile(`^rebaseline-[a-f0-9]{64}$`)

func reasonCode(e error) string {
	code, _, _ := strings.Cut(e.Error(), ":")
	return code
}

// status: control_plane rebaseline-status (read-only). Local files only; the
// live stage and Gate-side deny codes are on the Gate Devices page.
func (c *rebaselineCLI) status(args []string) error {
	f := flag.NewFlagSet("rebaseline-status", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	if f.Parse(args) != nil || f.NArg() != 0 {
		return errors.New("usage: control_plane rebaseline-status")
	}
	w := c.out
	if !c.isRoot() {
		fmt.Fprintln(w, "note: not root; root-owned files read as unavailable")
	}
	var blocking []string
	if a, _, e := c.readAnchor(); e != nil {
		fmt.Fprintf(w, "anchor: %s unavailable (%v)\n", c.anchorPath, e)
		blocking = append(blocking, reasonCode(e))
	} else {
		fmt.Fprintf(w, "anchor: %s autoRebaseline=%t\n", c.anchorPath, a.AutoRebaseline)
	}

	// Root provisioning bundle (identity facts; expiry is informational and
	// never blocking here: validation-setup only reads the facts).
	if c.source == nil {
		fmt.Fprintln(w, "root provisioning: unavailable (no source reader)")
	} else if src, e := c.source(); e != nil {
		fmt.Fprintf(w, "root provisioning: unavailable (%v)\n", e)
	} else if src.ProvisioningExpiresAt == 0 {
		fmt.Fprintln(w, "root provisioning: verified (expiry unknown)")
	} else {
		exp := time.Unix(src.ProvisioningExpiresAt, 0).UTC()
		state := "valid"
		if !time.Now().Before(exp) {
			state = "EXPIRED (facts still verify; backup/restore and source join offers need a fresh bundle or an active rebaseline)"
		}
		fmt.Fprintf(w, "root provisioning: expires %s, %s\n", exp.Format(time.RFC3339), state)
	}

	// Pending preparation / attempt dirs in the device state.
	entries, e := os.ReadDir(c.state)
	if e != nil {
		fmt.Fprintf(w, "pending: state %s unreadable (%v)\n", c.state, e)
		blocking = append(blocking, "state_unreadable")
	} else {
		_, active := os.Lstat(filepath.Join(c.state, rebaselineActiveFile))
		var attempts []string
		for _, d := range entries {
			if d.IsDir() && rebaselineAttemptDir.MatchString(d.Name()) {
				attempts = append(attempts, d.Name())
			}
		}
		prep := "none"
		var p rebaselinePreparation
		rootPrepared := false
		if raw, e := nodeRead(filepath.Join(c.state, rebaselinePreparationFile), 64<<10); e == nil {
			if json.Unmarshal(raw, &p) != nil || p.ExpiresAt == 0 {
				prep = "unreadable"
				blocking = append(blocking, "rebaseline_preparation_invalid")
			} else {
				rootPrepared = true
				exp := time.Unix(p.ExpiresAt, 0).UTC()
				prep = fmt.Sprintf("operation %s expires %s", p.OperationID, exp.Format(time.RFC3339))
				if time.Now().After(exp) {
					prep += " (expired)"
				}
			}
			clear(raw)
		} else if !errors.Is(e, os.ErrNotExist) {
			prep = "unreadable"
			blocking = append(blocking, "rebaseline_preparation_invalid")
		}
		fmt.Fprintf(w, "pending: preparation=%s active=%t attempts=%d\n", prep, active == nil, len(attempts))
		for _, a := range attempts {
			files, _ := os.ReadDir(filepath.Join(c.state, a))
			names := make([]string, 0, len(files))
			for _, f := range files {
				names = append(names, f.Name())
			}
			fmt.Fprintf(w, "  %s: %s\n", a, strings.Join(names, ", "))
		}
		if rootPrepared && active != nil {
			// The top-level preparation is the chain root and the durable write
			// fence; it stays until activation. What matters is the newest
			// linked attempt, not the root's own expiry.
			cur := statusCurrentAttempt(c.state, p)
			fmt.Fprintf(w, "current attempt: %s depth %d %s\n", cur.op, cur.depth, cur.describe())
			if cur.depth > 0 {
				fmt.Fprintf(w, "  chain root %s is superseded (kept as the write fence until activation)\n", p.OperationID)
			}
			blocking = append(blocking, cur.code)
			if obs, e := readRebaselineObservation(c.state); e == nil {
				step := obs.Step
				if step == "" {
					step = "none"
				}
				retry := "owner/authority wait"
				if obs.RetrySoon {
					retry = "retry in 1 minute (transient)"
				}
				fmt.Fprintf(w, "supervisor: checked %s operation %s stage %s step %s (%s)\n", time.Unix(obs.CheckedAt, 0).UTC().Format(time.RFC3339), obs.OperationID, obs.Stage, step, retry)
				live := obs.LiveSchemaSHA256
				if live == "" {
					live = "unavailable (" + obs.LiveSchemaError + ")"
				}
				match := "MISMATCH"
				if obs.LiveSchemaSHA256 != "" && obs.LiveSchemaSHA256 == obs.TargetSchemaSHA256 {
					match = "match"
				}
				fmt.Fprintf(w, "schema: live %s target %s prior %s (%s)\n", live, obs.TargetSchemaSHA256, obs.PriorSchemaSHA256, match)
				if obs.Reason != "" {
					blocking = append(blocking, obs.Reason)
				}
			} else if !errors.Is(e, os.ErrNotExist) {
				fmt.Fprintf(w, "supervisor: observation unreadable (%v)\n", e)
			} else {
				fmt.Fprintln(w, "supervisor: no observation yet (recorded on the next supervisor cycle)")
			}
		}
	}

	// The Admin runtime loop records every cycle, including stops before the
	// supervisor runs (enrollment/host version/device lock), with its reason.
	if lo, e := readPhysicalLoopObservation(c.state); e == nil {
		at := time.Unix(lo.CheckedAt, 0).UTC()
		stale := ""
		if time.Since(at) > 20*time.Minute {
			stale = " (stale: no runtime loop cycle for over 20 minutes)"
		}
		fmt.Fprintf(w, "runtime loop: checked %s status %q reached supervisor=%t%s\n", at.Format(time.RFC3339), lo.Status, lo.ReachedSupervisor, stale)
		if lo.Progress != "" {
			fmt.Fprintf(w, "  %s\n", lo.Progress)
		}
		if lo.Status == "Setup required" {
			blocking = append(blocking, "physical_loop_setup_required: "+lo.Progress)
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		fmt.Fprintf(w, "runtime loop: observation unreadable (%v)\n", e)
	} else {
		fmt.Fprintln(w, "runtime loop: no observation yet (the Admin physical runtime has not completed a cycle)")
	}

	// Validator ticks for an active assignment (same-node or detached): the
	// last status, its named reason and the next attempt.
	if vo, e := readRebaselineValidatorObservation(c.state); e == nil {
		at := time.Unix(vo.CheckedAt, 0).UTC()
		fmt.Fprintf(w, "validator: checked %s operation %s status %q", at.Format(time.RFC3339), vo.OperationID, vo.Status)
		if vo.NextAttemptAt != 0 {
			fmt.Fprintf(w, " next %s", time.Unix(vo.NextAttemptAt, 0).UTC().Format(time.RFC3339))
		}
		fmt.Fprintln(w)
		if vo.Reason != "" {
			fmt.Fprintf(w, "  reason: %s\n", vo.Reason)
			code, _, _ := strings.Cut(vo.Reason, ":")
			blocking = append(blocking, code)
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		fmt.Fprintf(w, "validator: observation unreadable (%v)\n", e)
	} else {
		fmt.Fprintln(w, "validator: no observation yet (recorded when the validator runs for an assignment)")
	}

	// Same-node validation readiness: the exact loader + key check the validator
	// uses, on the dedicated validation trust (the Join trust is not consulted).
	trustPath := configuredValidationTrustFile(c.home)
	if trustPath == "" {
		fmt.Fprintln(w, "same-node validation: invalid (same_node_validation_trust_invalid: WICK_VALIDATION_TRUST_FILE must be a clean absolute path)")
		blocking = append(blocking, "same_node_validation_trust_invalid")
	} else if _, e := os.Lstat(trustPath); e != nil {
		fmt.Fprintf(w, "same-node validation: not configured (no validation trust file at %s; run validation-setup)\n", trustPath)
	} else if t, _, e := readSameNodeValidationTrustAt(c.home); e != nil {
		fmt.Fprintf(w, "same-node validation: invalid (%v)\n", e)
		blocking = append(blocking, "same_node_validation_trust_invalid")
	} else if _, e := r2JoinRecovery(t); e != nil {
		fmt.Fprintf(w, "same-node validation: invalid (same_node_validation_key_invalid: %s does not match fingerprint %s)\n", t.RecoveryPrivatePath, t.RecoveryFingerprint)
		blocking = append(blocking, "same_node_validation_key_invalid")
	} else if _, e := readP256PublicDER(t.ReceiptPublicPath, "same_node_validation_receipt_pin_invalid"); e != nil {
		fmt.Fprintf(w, "same-node validation: invalid (%v)\n", e)
		blocking = append(blocking, "same_node_validation_receipt_pin_invalid")
	} else {
		fmt.Fprintf(w, "same-node validation: ready (trust %s, node %s, recovery fingerprint %s)\n", trustPath, t.Node, t.RecoveryFingerprint)
	}
	if jp := configuredReplicaTrustFile(c.home); jp != "" {
		if _, e := os.Lstat(jp); e == nil {
			fmt.Fprintf(w, "join trust: %s present (Join role; not used for same-node validation)\n", jp)
		}
	}

	// Effective R2 restore runtime and scratch. The CLI cannot read the Wick
	// Admin service config, so it prints what the plugin applies when that
	// config is empty; an explicit value there wins.
	fmt.Fprintln(w, "r2 restore runtime: on by default (off only when service config join_r2_restore_runtime=false)")
	if c.home != "" {
		sp := defaultR2ScratchPath(c.home)
		view, e := inspectR2Scratch(sp, c.state, filepath.Join(c.home, ".config", "wick-control-plane", "device-key"))
		fmt.Fprintf(w, "r2 scratch: %s %s (default; service config join_r2_plain_scratch overrides)\n", sp, view)
		if e != nil {
			blocking = append(blocking, reasonCode(e))
		}
	}

	// Last physical-chain checkpoint: newest file write in the journal the
	// sync supervisor actually uses. After activation that is the target's
	// own <state>/rebaseline-<op>/physical-chain; the prior chain is retained
	// unchanged and would otherwise look like a stale base.
	chainDir, chainLabel := filepath.Join(c.state, "physical-chain"), "physical-chain"
	if _, e := os.Lstat(filepath.Join(c.state, rebaselineActiveFile)); e == nil {
		dir, op, e := activeRebaselineChainDir(c.state)
		if e != nil {
			fmt.Fprintf(w, "active physical-chain: %v\n", e)
			blocking = append(blocking, reasonCode(e))
		} else {
			chainDir, chainLabel = dir, "physical-chain (active rebaseline "+short12(op)+")"
			fmt.Fprintln(w, "prior physical-chain: retained, not used after activation")
		}
	}
	var last time.Time
	_ = filepath.WalkDir(chainDir, func(_ string, d os.DirEntry, e error) error {
		if e == nil && d.Type().IsRegular() {
			if i, e := d.Info(); e == nil && i.ModTime().After(last) {
				last = i.ModTime()
			}
		}
		return nil
	})
	if last.IsZero() {
		fmt.Fprintf(w, "%s checkpoint: none\n", chainLabel)
	} else {
		fmt.Fprintf(w, "%s checkpoint: %s (%s ago)\n", chainLabel, last.UTC().Format(time.RFC3339), time.Since(last).Round(time.Second))
	}
	if len(blocking) == 0 {
		fmt.Fprintln(w, "blocking: none (local view; Gate Devices page shows the live stage)")
	} else {
		fmt.Fprintf(w, "blocking: %s (local view; Gate Devices page shows the live stage)\n", strings.Join(blocking, ", "))
	}
	return nil
}

type statusAttempt struct {
	op, code, stage string
	depth           int
	expiresAt       int64
	target          string
}

func (a statusAttempt) describe() string {
	d := a.stage
	if a.expiresAt > 0 {
		d += " expires " + time.Unix(a.expiresAt, 0).UTC().Format(time.RFC3339)
	}
	if a.target != "" {
		d += " target " + a.target
	}
	return d
}

// statusCurrentAttempt follows rebaseline-expired-recovery.json next links
// from the root preparation (read-only diagnostic; the supervisor verifies
// the same links cryptographically).
func statusCurrentAttempt(state string, root rebaselinePreparation) statusAttempt {
	cur := statusAttempt{op: root.OperationID, expiresAt: root.ExpiresAt, target: statusSelectionTarget(state)}
	for i := 0; i < 64; i++ {
		var r rebaselineExpiredRecoveryRecord
		raw, e := nodeRead(filepath.Join(state, "rebaseline-"+cur.op, rebaselineExpiredRecoveryFile), 8192)
		if e != nil || json.Unmarshal(raw, &r) != nil || r.Decision.Status != "expired-unsigned-abandoned" || !recoveryFingerprint.MatchString(r.NextOperationID) {
			break
		}
		next := statusAttempt{op: r.NextOperationID, depth: cur.depth + 1, target: cur.target}
		dir := filepath.Join(state, "rebaseline-"+next.op)
		if t := statusSelectionTarget(dir); t != "" {
			next.target = t
		}
		var rt rebaselineSchemaRetarget
		if raw, e := nodeRead(filepath.Join(dir, rebaselineSchemaRetargetFile), 8192); e == nil && json.Unmarshal(raw, &rt) == nil {
			next.target = rt.TargetSchemaSHA256
		}
		var p rebaselinePreparation
		if raw, e := nodeRead(filepath.Join(dir, rebaselinePreparationFile), 64<<10); e == nil && json.Unmarshal(raw, &p) == nil {
			next.expiresAt = p.ExpiresAt
		}
		cur = next
	}
	switch {
	case cur.expiresAt == 0:
		cur.stage, cur.code = "unprepared (schema selected, no preparation yet)", "rebaseline_attempt_unprepared"
	case time.Now().Unix() >= cur.expiresAt:
		cur.stage, cur.code = "prepared (expired, awaiting release)", "rebaseline_attempt_expired"
	default:
		cur.stage, cur.code = "prepared", "rebaseline_pending"
	}
	return cur
}

func statusSelectionTarget(dir string) string {
	var sel rebaselineSchemaSelection
	if raw, e := nodeRead(filepath.Join(dir, rebaselineSchemaSelectionFile), 8192); e == nil && json.Unmarshal(raw, &sel) == nil {
		return sel.TargetSchemaSHA256
	}
	return ""
}

func readRebaselineObservation(state string) (rebaselineSupervisorObservation, error) {
	var obs rebaselineSupervisorObservation
	raw, e := nodeRead(filepath.Join(state, rebaselineSupervisorObservationFile), 8192)
	if e != nil {
		return obs, e
	}
	if json.Unmarshal(raw, &obs) != nil {
		return obs, errors.New("rebaseline_observation_invalid: not a supervisor observation record")
	}
	return obs, nil
}

func readPhysicalLoopObservation(state string) (physicalLoopObservation, error) {
	var obs physicalLoopObservation
	raw, e := nodeRead(filepath.Join(state, physicalLoopObservationFile), 8192)
	if e != nil {
		return obs, e
	}
	defer clear(raw)
	if json.Unmarshal(raw, &obs) != nil {
		return obs, errors.New("physical_loop_observation_invalid: not a runtime loop record")
	}
	return obs, nil
}
