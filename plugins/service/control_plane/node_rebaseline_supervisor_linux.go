//go:build linux && !android

package main

import (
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
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
	"golang.org/x/sys/unix"
)

// Production default; a var only so tests can point it at a temp dir.
var rebaselineSourceAnchorPath = "/etc/wick/control-plane/rebaseline-source-anchor.json"

const rebaselineSourceAnchorFormat = "wick-control-plane-rebaseline-source-anchor-v1"
const rebaselineSourceProposalFile = "rebaseline-proposal-reference.json"
const rebaselineSourceCompletedFile = "rebaseline-source-completed.json"

var errRebaselinePending = errors.New("exact rebaseline operation pending signed approval, staged validation or activation")

type rebaselineSourceAnchor struct {
	Format                       string                          `json:"format"`
	Workspace                    string                          `json:"workspace"`
	SourceNode                   string                          `json:"sourceNode"`
	GraphID                      string                          `json:"graphId"`
	WorkspaceRecoveryPublicPath  string                          `json:"workspaceRecoveryPublicPath"`
	WorkspaceRecoveryFingerprint string                          `json:"workspaceRecoveryFingerprint"`
	TargetSchemaSHA256           *string                         `json:"targetSchemaSHA256,omitempty"`
	RetrySchemaApproval          *rebaselineSchemaRetarget       `json:"retrySchemaApproval,omitempty"`
	RetryContinuationApproval    *rebaselineContinuationApproval `json:"retryContinuationApproval,omitempty"`
	// Owner opt-in (root-owned file): take the target schema from the verified
	// drift digest and retry expired attempts without the bounded continuation.
	// Pairs with REBASELINE_AUTO_APPROVE on the Security and signer Workers.
	AutoRebaseline bool `json:"autoRebaseline,omitempty"`
}

type rebaselineSourceCompleted struct {
	OperationID    string `json:"operationId"`
	ProposalSHA256 string `json:"proposalSHA256"`
	ManifestSHA256 string `json:"manifestSHA256"`
	ReceiptSHA256  string `json:"receiptSHA256"`
}

// Explicit root-owned configuration, never inferred from a source-selected
// public key. Public bytes must reproduce the previous encrypted workspace
// envelope fingerprint; existing independently pinned custody remains required.
func readRebaselineSourceAnchor(o nodeOptions, cfg loadedPhysical, path string) (rebaselineSourceAnchor, error) {
	var a rebaselineSourceAnchor
	if os.Geteuid() != 0 || !canonicalNodePath(path) {
		return a, rebaselineStop("rebaseline_anchor_unavailable", "supervisor is not root or anchor path is not canonical")
	}
	if !rootOwnedRebaselinePath(path) {
		return a, rebaselineStop("rebaseline_anchor_unavailable", path+" must be a root-owned 0600 file under root-owned parents")
	}
	raw, e := nodeRead(path, 8192)
	if e != nil {
		return a, rebaselineStop("rebaseline_anchor_unavailable", "read "+path+": "+e.Error())
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &a) || a.Format != rebaselineSourceAnchorFormat ||
		a.Workspace != cfg.root.Workspace || a.SourceNode != cfg.root.NodeID || a.GraphID != cfg.root.GraphID ||
		!canonicalNodePath(a.WorkspaceRecoveryPublicPath) || !recoveryFingerprint.MatchString(a.WorkspaceRecoveryFingerprint) ||
		(a.TargetSchemaSHA256 != nil && !recoveryFingerprint.MatchString(*a.TargetSchemaSHA256)) ||
		(a.RetrySchemaApproval != nil && (!a.RetrySchemaApproval.valid() || a.TargetSchemaSHA256 == nil ||
			*a.TargetSchemaSHA256 != a.RetrySchemaApproval.TargetSchemaSHA256)) ||
		(a.RetryContinuationApproval != nil && (!a.RetryContinuationApproval.valid() || a.TargetSchemaSHA256 == nil || *a.TargetSchemaSHA256 != a.RetryContinuationApproval.TargetSchemaSHA256)) {
		return a, rebaselineStop("rebaseline_anchor_invalid", "anchor format/identity/pins do not match this node's signed workspace, node and graph")
	}
	old, e := readPreparedEnvelopeMode(o.state, a.Workspace, a.SourceNode, true)
	if e != nil {
		return a, rebaselineStop("rebaseline_anchor_invalid", "prior prepared workspace envelope unreadable")
	}
	defer clear(old.Ciphertext)
	if old.Intent.RecoveryFingerprint != a.WorkspaceRecoveryFingerprint || old.Intent.KeyID != cfg.policy.Remote.BaselineKeyID || old.Intent.KeyEpoch != cfg.policy.Remote.BaselineKeyEpoch {
		return a, rebaselineStop("rebaseline_anchor_invalid", "workspaceRecoveryFingerprint or baseline key does not match the prior workspace envelope")
	}
	if !rootOwnedRebaselinePath(a.WorkspaceRecoveryPublicPath) {
		return a, rebaselineStop("rebaseline_anchor_invalid", "workspaceRecoveryPublicPath must be root-owned 0600")
	}
	pub, e := nodeRead(a.WorkspaceRecoveryPublicPath, 4096)
	defer clear(pub)
	if e != nil || provisioningHash(pub) != a.WorkspaceRecoveryFingerprint {
		return a, rebaselineStop("rebaseline_anchor_invalid", "workspace recovery public key does not reproduce workspaceRecoveryFingerprint")
	}
	if a.AutoRebaseline {
		a.TargetSchemaSHA256, a.RetrySchemaApproval = autoRebaselineAnchorTarget(o.state, cfg), nil
	}
	return a, nil
}

// Automatic mode ignores a manual target pin and a manual retry-schema
// approval (both may be stale after a core upgrade). The target is the
// pending attempt's immutable retained selection or recorded retarget, which
// the supervisor keeps equal to the live schema; with no attempt yet, begin
// takes the verified drift digest. Same schema as the signed prior -> nil.
func autoRebaselineAnchorTarget(state string, cfg loadedPhysical) *string {
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || attempt.TargetSchema == cfg.policy.Source.Capture.ExpectedSchema || !recoveryFingerprint.MatchString(attempt.TargetSchema) {
		return nil
	}
	t := attempt.TargetSchema
	return &t
}

// Automatic mode target: the schema digest the verified drift error names.
// Any other trigger keeps the old schema (delta-budget rebaseline).
func autoRebaselineSchemaTarget(old string, trigger error) string {
	var drift *sqlitepages.VerifiedSchemaDriftError
	if errors.As(trigger, &drift) && drift != nil && recoveryFingerprint.MatchString(drift.TargetSHA256) {
		return drift.TargetSHA256
	}
	return old
}

// Cheap read of the owner opt-in used where the full anchor is not loaded.
// Any read/ownership/decoding problem means "off" (old bounded behaviour).
func rebaselineAutoConfigured() bool {
	if !rootOwnedRebaselinePath(rebaselineSourceAnchorPath) {
		return false
	}
	raw, e := nodeRead(rebaselineSourceAnchorPath, 8192)
	if e != nil {
		return false
	}
	defer clear(raw)
	var a rebaselineSourceAnchor
	return json.Unmarshal(raw, &a) == nil && a.Format == rebaselineSourceAnchorFormat && a.AutoRebaseline
}

// Manual mode stops at the bounded attempt count and waits for the owner
// continuation; automatic mode keeps retrying expired attempts.
func rebaselineRetryLimited(depth int, auto bool) bool {
	return !auto && depth >= maxRebaselineRetryAttempts
}

func rootOwnedRebaselinePath(path string) bool {
	if !canonicalNodePath(path) {
		return false
	}
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || !nodePrivateFile(st) || st.Mode&0777 != 0600 || st.Uid != 0 {
		return false
	}
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		if unix.Lstat(p, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != 0 || st.Mode&0022 != 0 {
			return false
		}
		if p == "/" {
			return true
		}
	}
}

// Pending selection is a durable fence, not an authorization. A corrupted
// or unconfigured pending operation blocks old writes, rather than falling
// silently back to an old physical root. An active selector is verified by
// the normal physical loader and must never be treated as pending again.
func rebaselineSourcePending(state string) (bool, error) {
	if _, e := os.Lstat(filepath.Join(state, rebaselineActiveFile)); e == nil {
		return false, nil
	} else if !os.IsNotExist(e) {
		return false, e
	}
	if _, e := os.Lstat(filepath.Join(state, rebaselinePreparationFile)); e == nil {
		return true, nil
	} else if !os.IsNotExist(e) {
		return false, e
	}
	return false, nil
}

func readRebaselineSourceReference(child *os.File) (nodeclient.RebaselineSourceProposalResult, error) {
	var ref nodeclient.RebaselineSourceProposalResult
	raw, e := nodeRead(filepath.Join(child.Name(), rebaselineSourceProposalFile), 8192)
	if e != nil {
		return ref, e
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &ref) || !recoveryFingerprint.MatchString(ref.ProposalSHA256) || ref.Status != "awaiting-owner" {
		return ref, errRebaselineSource
	}
	return ref, nil
}

// rebaselineActivationFastWindow: right after the staged source completes,
// the authority-side chain (validation prepare, validator report, activation)
// advances on each poll, so poll every minute. Past this window the poll
// drops to the normal 15-minute wait to keep idle Durable Object traffic low.
const rebaselineActivationFastWindow = 20 * time.Minute

func rebaselineAwaitingActivation(child *os.File, op string, now time.Time, refusal ...error) error {
	detail := "staged source complete for " + op + "; waiting for activation"
	// While the authority is still preparing validation or waiting for the
	// validator's report, the chain is actively progressing: keep the 1-minute
	// poll regardless of the fast window, and name the refusal.
	if reason := rebaselineActivationProgressing(refusal...); reason != "" {
		return rebaselineWait("rebaseline_awaiting_activation", detail+" ("+reason+"; polling every minute)")
	}
	if st, e := os.Stat(filepath.Join(child.Name(), rebaselineSourceCompletedFile)); e == nil && now.Sub(st.ModTime()) > rebaselineActivationFastWindow {
		return rebaselineWait("rebaseline_awaiting_activation_slow", detail+" (polling every 15 minutes)")
	}
	return rebaselineWait("rebaseline_awaiting_activation", detail)
}

// rebaselineActivationProgressing returns the authority refusal code when an
// activation read was refused only because validation is still in progress
// (prepare or validator report pending), else "".
func rebaselineActivationProgressing(refusal ...error) string {
	for _, e := range refusal {
		// A read that hit the node's request limit may have raced a server
		// side commit: poll again soon so the retained activation is picked up.
		if errors.Is(e, context.DeadlineExceeded) {
			return "activation_read_timeout"
		}
		var refused *nodeclient.RebaselineSourceRefused
		if e == nil || !errors.As(e, &refused) {
			continue
		}
		// activation_pending: the owner DO alarm is running the commit pass.
		for _, code := range []string{"activation_awaiting_validator_report", "activation_validation_preparing", "activation_pending"} {
			if strings.HasSuffix(refused.Reason, ":"+code) || refused.Reason == code {
				return code
			}
		}
	}
	return ""
}

// rebaselineReleasePending: after an expired attempt asked the authority, a
// recorded "retained" answer (auto release may still follow) or a recorded
// release whose next attempt is not linked yet is polled every minute for
// rebaselineActivationFastWindow after the record was written, then falls
// back to the 15-minute cadence. Hard errors keep their own reason.
func rebaselineReleasePending(child *os.File, attempt rebaselineAttempt, cause error, now time.Time) error {
	detail := "no linked retry after expired attempt " + attempt.OperationID
	wrapped := rebaselineWrap(cause, "rebaseline_retry_link_pending", detail)
	if !errors.Is(cause, errRebaselinePending) || attempt.Preparation == nil {
		return wrapped
	}
	st, e := os.Stat(filepath.Join(child.Name(), rebaselineExpiredRecoveryFile))
	if e != nil {
		return wrapped
	}
	r, e := readExpiredRecovery(child, *attempt.Preparation, attempt.TargetSchema)
	if e != nil || r == nil {
		return wrapped
	}
	switch {
	case r.Decision.Status == "retained":
		detail = "authority retained expired attempt " + attempt.OperationID + "; asking again for release"
	case r.NextOperationID != "":
		detail = "authority released expired attempt " + attempt.OperationID + "; linking retry " + r.NextOperationID
	default:
		return wrapped
	}
	if now.Sub(st.ModTime()) > rebaselineActivationFastWindow {
		return rebaselineWait("rebaseline_release_pending_slow", detail+" (polling every 15 minutes)")
	}
	return rebaselineWait("rebaseline_release_pending", detail)
}

func rebaselineSourceCompletedLocally(child *os.File, op, digest string) (bool, error) {
	raw, e := nodeRead(filepath.Join(child.Name(), rebaselineSourceCompletedFile), 8192)
	if os.IsNotExist(e) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	defer clear(raw)
	var m rebaselineSourceCompleted
	if !decodeCanonicalBaseline(raw, &m) || m.OperationID != op || m.ProposalSHA256 != digest || !recoveryFingerprint.MatchString(m.ManifestSHA256) || !recoveryFingerprint.MatchString(m.ReceiptSHA256) {
		return false, errRebaselineSource
	}
	return true, nil
}

func recordRebaselineSourceComplete(child *os.File, cfg loadedPhysical, p nodeBaselinePolicy, operationID, digest string) error {
	j, e := baselineJournal(child, p)
	if e != nil {
		return e
	}
	prepared, ack, e := readAcknowledgedBaseline(j, p, cfg.receipt)
	if e != nil {
		return e
	}
	receipt, e := json.Marshal(ack.Receipt)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(rebaselineSourceCompleted{operationID, digest, prepared.ManifestSHA256, provisioningHash(receipt)})
	if e != nil {
		return e
	}
	return nodePublish(child, rebaselineSourceCompletedFile, raw)
}

// Initial triggers are verified changed-page budget exhaustion or a
// separately pinned exact schema transition. No generic restore error invokes
// it. The root-protected anchor is absent by default.
func beginManagedRebaselineSource(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, cfg loadedPhysical, trigger error, out io.Writer) error {
	if _, e := os.Lstat(filepath.Join(o.state, rebaselineActiveFile)); !os.IsNotExist(e) {
		return rebaselineWait("rebaseline_active_present", "an active rebaseline selection already exists")
	}
	a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if e != nil {
		return e
	}
	target := a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema)
	if a.AutoRebaseline {
		target = autoRebaselineSchemaTarget(cfg.policy.Source.Capture.ExpectedSchema, trigger)
	}
	if a.RetrySchemaApproval != nil {
		return rebaselineStop("rebaseline_retry_approval_without_attempt", "anchor retrySchemaApproval is set but no attempt is pending")
	}
	if !rebaselineSchemaTriggerAllowed(cfg.policy.Source.Capture.ExpectedSchema, target, trigger) {
		return rebaselineStop("rebaseline_trigger_target_mismatch", "trigger does not name target schema "+target+" (pinned anchor target differs from the verified drift digest)")
	}
	if target != cfg.policy.Source.Capture.ExpectedSchema {
		if e = checkRebaselineSourceSchema(ctx, cfg.policy.Source, target); e != nil {
			return e
		}
	}
	op := provisioningHash([]byte("wick/control-plane-rebaseline-native-operation/v1\x00" + cfg.digest))
	// Retain immutable schema selection BEFORE the durable preparation marker.
	// A crash between key preparation and proposal cannot retarget the stage.
	if retainRebaselineSchemaSelection(dir, cfg, op, target) != nil {
		return rebaselineStop("rebaseline_schema_selection_conflict", "a different schema selection is already retained for operation "+op)
	}

	if e = runNativeRebaselineSource(ctx, o, dir, meta, node, session, op, a.WorkspaceRecoveryPublicPath, target, out); e != nil {
		return e
	}
	return errRebaselinePending
}

// Resume exactly the retained operation, first checking durable finalization;
// a lost activation acknowledgement must not start old uploads. Never infer
// authorization from a local stage or completion marker.
func resumeManagedRebaselineSource(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, out io.Writer) error {
	cfg, e := loadOriginalPhysicalProvision(o, dir, meta, node)
	if e != nil {
		return rebaselineStop("rebaseline_original_policy_unavailable", "original physical provision does not load: "+e.Error())
	}
	a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if e != nil {
		return e
	}
	attempt, e := resolveRebaselineAttempt(o.state, cfg)
	if e != nil {
		return rebaselineAttemptError(e)
	}
	target := a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema)
	if target != attempt.TargetSchema && (a.RetrySchemaApproval == nil || a.RetrySchemaApproval.TargetSchemaSHA256 != target ||
		attempt.Preparation != nil || attempt.SchemaRetarget != nil || !exactRetrySchemaRetarget(cfg, attempt, *a.RetrySchemaApproval)) {
		return rebaselineStop("rebaseline_anchor_target_mismatch", "anchor targetSchemaSHA256 "+target+" differs from attempt "+attempt.OperationID+" target "+attempt.TargetSchema+" and no exact retrySchemaApproval covers it (set autoRebaseline=true or fix the pin)")
	}
	child, e := ensureRebaselineAttemptChild(dir, attempt.OperationID)
	if e != nil {
		return rebaselineStop("rebaseline_attempt_dir_unavailable", "attempt directory for "+attempt.OperationID+": "+e.Error())
	}
	defer child.Close()
	if target != attempt.TargetSchema {
		if a.RetrySchemaApproval == nil || a.RetrySchemaApproval.TargetSchemaSHA256 != target ||
			recordRetrySchemaRetarget(ctx, child, cfg, attempt, *a.RetrySchemaApproval, func(c context.Context) error {
				if checkRebaselineSourceSchema(c, cfg.policy.Source, target) != nil {
					return errRebaselineSource
				}
				fresh, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
				if e != nil || fresh.RetrySchemaApproval == nil || *fresh.RetrySchemaApproval != *a.RetrySchemaApproval ||
					fresh.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != target {
					return errRebaselineSource
				}
				return nil
			}) != nil {
			return rebaselineStop("rebaseline_manual_retarget_failed", "manual retrySchemaApproval for "+attempt.OperationID+" refused (live schema differs from the pin or attempt already prepared)")
		}
		attempt, e = resolveRebaselineAttempt(o.state, cfg)
		if e != nil || attempt.OperationID != a.RetrySchemaApproval.OperationID || attempt.TargetSchema != target ||
			attempt.SchemaRetarget == nil || *attempt.SchemaRetarget != *a.RetrySchemaApproval || attempt.Preparation != nil {
			return rebaselineStop("rebaseline_manual_retarget_failed", "manual retarget recorded but the attempt chain does not resolve to it")
		}
	}
	if attempt.ContinuationApproval != nil && (a.RetryContinuationApproval == nil || *a.RetryContinuationApproval != *attempt.ContinuationApproval) {
		return rebaselineWait("rebaseline_continuation_required", "attempt "+attempt.OperationID+" needs the owner continuation approval in the anchor")
	}
	if attempt.SchemaRetarget != nil && !a.AutoRebaseline && (a.RetrySchemaApproval == nil || *a.RetrySchemaApproval != *attempt.SchemaRetarget) {
		return rebaselineStop("rebaseline_retarget_approval_mismatch", "attempt "+attempt.OperationID+" was retargeted but the anchor retrySchemaApproval no longer matches it")
	}
	if attempt.Preparation != nil {
		// An expired attempt can no longer be activated: after one activation
		// read (a commit may have landed just before expiry) it always takes
		// the expiry/release branch below, never the awaiting-activation wait.
		expired := attempt.Preparation.ExpiresAt <= time.Now().Unix()
		ref, e := readRebaselineSourceReference(child)
		if e == nil {
			complete, cerr := rebaselineSourceCompletedLocally(child, attempt.OperationID, ref.ProposalSHA256)
			if cerr != nil {
				return rebaselineStop("rebaseline_completion_marker_invalid", cerr.Error())
			}
			// Activation is read only once the staged upload completed locally
			// (or once after expiry): before approval/upload it can only be
			// refused (activation_validation_preparing) and costs a proof pass.
			var activationErr error
			if complete || expired {
				if activationErr = activateNativeRebaselineSource(ctx, o, dir, meta, node, session, attempt.OperationID, ref.ProposalSHA256); activationErr == nil {
					return nil
				}
			}
			if complete && !expired {
				return rebaselineAwaitingActivation(child, attempt.OperationID, time.Now(), activationErr)
			}
		} else if !os.IsNotExist(e) {
			return rebaselineStop("rebaseline_proposal_reference_invalid", "attempt "+attempt.OperationID+": "+e.Error())
		}
		if attempt.Preparation.ExpiresAt <= time.Now().Unix() {
			if e = recoverManagedExpiredRebaseline(ctx, o, dir, child, meta, node, session, cfg, attempt); !errors.Is(e, errRebaselinePending) {
				return rebaselineAtStep("expired-recovery", rebaselineWrap(e, "rebaseline_expired_recovery_failed", "expired attempt "+attempt.OperationID+" not released by authority"))
			}
			next, e := linkedRetryAfterRecovery(ctx, o.state, cfg, attempt)
			if e != nil {
				return rebaselineAtStep("retry-link", rebaselineReleasePending(child, attempt, e, time.Now()))
			}
			if next.ContinuationApproval != nil {
				current, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
				if e != nil || current.RetryContinuationApproval == nil || *current.RetryContinuationApproval != *next.ContinuationApproval || current.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != next.TargetSchema {
					return rebaselineWait("rebaseline_continuation_required", "retry "+next.OperationID+" needs the owner continuation approval in the anchor")
				}
			}
			nextChild, e := ensureRebaselineAttemptChild(dir, next.OperationID)
			if e != nil {
				return rebaselineStop("rebaseline_attempt_dir_unavailable", "attempt directory for "+next.OperationID+": "+e.Error())
			}
			defer nextChild.Close()
			child, attempt = nextChild, next
		}
	}
	if attempt.Preparation == nil {
		// Continue the exact newly linked attempt immediately, or restore
		// its private schema marker after a crash. No old write is reopened.
		if attempt.SchemaRetarget == nil && retainRebaselineSchemaSelection(child, cfg, attempt.OperationID, attempt.TargetSchema) != nil {
			return rebaselineStop("rebaseline_schema_selection_conflict", "attempt "+attempt.OperationID+" already retains a different schema selection")
		}
		if a.AutoRebaseline {
			readLive := func(c context.Context) (string, error) {
				return readRebaselineSourceSchema(c, cfg.policy.Source, func(string) bool { return true })
			}
			if attempt, e = autoRetargetRebaselineAttempt(ctx, o.state, child, cfg, attempt, readLive, rebaselineAutoConfigured); e != nil {
				return rebaselineAtStep("auto-retarget", e)
			}
		}
	}
	if e = runNativeRebaselineSource(ctx, o, dir, meta, node, session, attempt.OperationID, a.WorkspaceRecoveryPublicPath, attempt.TargetSchema, out); e != nil {
		return e
	}
	return errRebaselinePending
}

// rebaselineAttemptError names why the retained attempt chain does not resolve.
func rebaselineAttemptError(e error) error {
	if errors.Is(e, errRebaselinePending) {
		return rebaselineWrap(e, "rebaseline_retry_limit_or_continuation", "attempt chain needs an owner continuation (manual mode retry limit or a recorded continuation grant)")
	}
	return rebaselineWrap(e, "rebaseline_attempt_chain_invalid", "retained attempt chain does not verify against the current signed physical policy: "+e.Error())
}

// rebaselineWrap keeps an already specific reason; otherwise it attaches one
// to the original sentinel (pending stays pending, anything else is a stop).
func rebaselineWrap(e error, code, detail string) error {
	var stop *rebaselineStopError
	if errors.As(e, &stop) {
		return e
	}
	if errors.Is(e, errRebaselinePending) {
		return rebaselineWait(code, detail)
	}
	if e == nil {
		return nil
	}
	return &rebaselineStopError{base: e, code: code, detail: detail}
}

const rebaselineSupervisorObservationFile = "rebaseline-supervisor-observation.json"

// rebaselineSupervisorObservation is diagnostic only (like the physical
// recovery stage): it never authorizes anything and is never read back by
// the supervisor. rebaseline-status prints it as the exact blocking reason.
type rebaselineSupervisorObservation struct {
	CheckedAt   int64  `json:"checkedAt"`
	Reason      string `json:"reason"`
	OperationID string `json:"operationId,omitempty"`
	Depth       int    `json:"depth"`
	Stage       string `json:"stage,omitempty"`
	// Step is the supervisor step the run stopped at (approval-read,
	// envelope-mirror, staged-capture, ...). RetrySoon marks a transport,
	// timeout or rate-limit stop: the runtime loop retries in one minute.
	Step      string `json:"step,omitempty"`
	RetrySoon bool   `json:"retrySoon,omitempty"`
	// StagingWaits counts consecutive runs of this operation stopped by the
	// authority's staging state (pending/failed); RetryAfterSeconds is the
	// resulting backoff (1, 2, 5, then 15 minutes).
	StagingWaits         int    `json:"stagingWaits,omitempty"`
	RetryAfterSeconds    int64  `json:"retryAfterSeconds,omitempty"`
	PreparationExpiresAt int64  `json:"preparationExpiresAt,omitempty"`
	PriorSchemaSHA256    string `json:"priorSchemaSHA256,omitempty"`
	TargetSchemaSHA256   string `json:"targetSchemaSHA256,omitempty"`
	LiveSchemaSHA256     string `json:"liveSchemaSHA256,omitempty"`
	LiveSchemaError      string `json:"liveSchemaError,omitempty"`
}

// Resume gets its own bound inside the physical tick: long enough for staged
// capture/upload (minutes), short enough to leave the observation time to be
// recorded before the tick's 30 minute context ends. Heartbeats run in the
// separate pairing loop with their own request limit and are not affected.
const rebaselineResumeLimit = 25 * time.Minute
const rebaselineObservationLimit = 30 * time.Second

// observeRebaselineSupervisorDetached records the observation on a short
// context of its own, so an expired resume deadline cannot also blank the
// live schema read in the record.
func observeRebaselineSupervisorDetached(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, result error, log io.Writer) rebaselineSupervisorObservation {
	obsCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rebaselineObservationLimit)
	defer cancel()
	return observeRebaselineSupervisor(obsCtx, o, dir, meta, node, result, log)
}

// observeRebaselineSupervisor records and logs why resume stopped. Reads only
// local state and the live catalog digest; every failure is reported in the
// record instead of being dropped.
func observeRebaselineSupervisor(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, result error, log io.Writer) rebaselineSupervisorObservation {
	obs := rebaselineSupervisorObservation{CheckedAt: time.Now().Unix(), Reason: rebaselineStopReason(result),
		Step: rebaselineErrorStep(result), RetrySoon: rebaselineRetrySoon(result) || rebaselinePollSoon(result)}
	if cfg, e := loadOriginalPhysicalProvision(o, dir, meta, node); e == nil {
		obs.PriorSchemaSHA256 = cfg.policy.Source.Capture.ExpectedSchema
		if attempt, e := resolveRebaselineAttempt(o.state, cfg); e == nil {
			obs.OperationID, obs.Depth, obs.TargetSchemaSHA256 = attempt.OperationID, attempt.Depth, attempt.TargetSchema
			obs.Stage = rebaselineAttemptStage(attempt)
			if attempt.Preparation != nil {
				obs.PreparationExpiresAt = attempt.Preparation.ExpiresAt
			}
		} else {
			obs.Stage = "unresolved: " + e.Error()
		}
		if live, e := readRebaselineSourceSchema(ctx, cfg.policy.Source, func(string) bool { return true }); e == nil {
			obs.LiveSchemaSHA256 = live
		} else {
			obs.LiveSchemaError = e.Error()
		}
	} else {
		obs.Stage = "original policy unavailable: " + e.Error()
	}
	var wait *nodeclient.RebaselineStagingWait
	if errors.As(result, &wait) {
		obs.StagingWaits = nextRebaselineStagingWaits(dir.Name(), obs.OperationID)
		obs.RetrySoon = false
		obs.RetryAfterSeconds = int64(rebaselineStagingBackoff(obs.StagingWaits) / time.Second)
	}
	if raw, e := json.Marshal(obs); e == nil {
		if e = replacePhysicalMetadata(dir, rebaselineSupervisorObservationFile, raw); e != nil && log != nil {
			fmt.Fprintf(log, "control_plane rebaseline: observation not recorded: %v\n", e)
		}
	}
	if log != nil {
		fmt.Fprintf(log, "control_plane rebaseline: blocking: %s (operation %s depth %d stage %s step %s retry_soon %t target %s live %s%s)\n",
			obs.Reason, obs.OperationID, obs.Depth, obs.Stage, obs.Step, obs.RetrySoon, obs.TargetSchemaSHA256, obs.LiveSchemaSHA256, obs.LiveSchemaError)
	}
	return obs
}

// rebaselineStagingBackoff: delay before the n-th consecutive approval read
// that the authority answered with a staging state. Each read costs Gate and
// Durable Object calls while the owner DO stages off the request path.
func rebaselineStagingBackoff(n int) time.Duration {
	ladder := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute}
	if n < 1 {
		n = 1
	}
	if n > len(ladder) {
		n = len(ladder)
	}
	return ladder[n-1]
}

// nextRebaselineStagingWaits continues the count from the previous record
// of the same operation; another operation or any other stop restarts at 1.
func nextRebaselineStagingWaits(state, operationID string) int {
	if prev, e := readRebaselineObservation(state); e == nil && prev.StagingWaits > 0 && prev.OperationID == operationID {
		return prev.StagingWaits + 1
	}
	return 1
}

func rebaselineAttemptStage(a rebaselineAttempt) string {
	switch {
	case a.Preparation == nil && a.SchemaRetarget != nil:
		return "retargeted-unprepared"
	case a.Preparation == nil:
		return "schema-selected-unprepared"
	case a.Preparation.ExpiresAt <= time.Now().Unix():
		return "prepared-expired"
	}
	return "prepared"
}
