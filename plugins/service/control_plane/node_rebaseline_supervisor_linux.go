//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
		return a, errRebaselineSource
	}
	if !rootOwnedRebaselinePath(path) {
		return a, errRebaselineSource
	}
	raw, e := nodeRead(path, 8192)
	if e != nil {
		return a, e
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &a) || a.Format != rebaselineSourceAnchorFormat ||
		a.Workspace != cfg.root.Workspace || a.SourceNode != cfg.root.NodeID || a.GraphID != cfg.root.GraphID ||
		!canonicalNodePath(a.WorkspaceRecoveryPublicPath) || !recoveryFingerprint.MatchString(a.WorkspaceRecoveryFingerprint) ||
		(a.TargetSchemaSHA256 != nil && !recoveryFingerprint.MatchString(*a.TargetSchemaSHA256)) ||
		(a.RetrySchemaApproval != nil && (!a.RetrySchemaApproval.valid() || a.TargetSchemaSHA256 == nil ||
			*a.TargetSchemaSHA256 != a.RetrySchemaApproval.TargetSchemaSHA256)) ||
		(a.RetryContinuationApproval != nil && (!a.RetryContinuationApproval.valid() || a.TargetSchemaSHA256 == nil || *a.TargetSchemaSHA256 != a.RetryContinuationApproval.TargetSchemaSHA256)) {
		return a, errRebaselineSource
	}
	old, e := readPreparedEnvelopeMode(o.state, a.Workspace, a.SourceNode, true)
	if e != nil {
		return a, errRebaselineSource
	}
	defer clear(old.Ciphertext)
	if old.Intent.RecoveryFingerprint != a.WorkspaceRecoveryFingerprint || old.Intent.KeyID != cfg.policy.Remote.BaselineKeyID || old.Intent.KeyEpoch != cfg.policy.Remote.BaselineKeyEpoch {
		return a, errRebaselineSource
	}
	if !rootOwnedRebaselinePath(a.WorkspaceRecoveryPublicPath) {
		return a, errRebaselineSource
	}
	pub, e := nodeRead(a.WorkspaceRecoveryPublicPath, 4096)
	defer clear(pub)
	if e != nil || provisioningHash(pub) != a.WorkspaceRecoveryFingerprint {
		return a, errRebaselineSource
	}
	// Automatic mode has no pinned target: the pending attempt's immutable
	// retained schema selection (verified offline at begin) is the target.
	if a.AutoRebaseline && a.TargetSchemaSHA256 == nil {
		if attempt, e := resolveRebaselineAttempt(o.state, cfg); e == nil &&
			attempt.TargetSchema != cfg.policy.Source.Capture.ExpectedSchema && recoveryFingerprint.MatchString(attempt.TargetSchema) {
			t := attempt.TargetSchema
			a.TargetSchemaSHA256 = &t
		}
	}
	return a, nil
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
		return errRebaselinePending
	}
	a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if e != nil {
		return e
	}
	target := a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema)
	if a.AutoRebaseline && a.TargetSchemaSHA256 == nil {
		target = autoRebaselineSchemaTarget(cfg.policy.Source.Capture.ExpectedSchema, trigger)
	}
	if a.RetrySchemaApproval != nil || !rebaselineSchemaTriggerAllowed(cfg.policy.Source.Capture.ExpectedSchema, target, trigger) {
		return errRebaselineSource
	}
	if target != cfg.policy.Source.Capture.ExpectedSchema && checkRebaselineSourceSchema(ctx, cfg.policy.Source, target) != nil {
		return errRebaselineSource
	}
	op := provisioningHash([]byte("wick/control-plane-rebaseline-native-operation/v1\x00" + cfg.digest))
	// Retain immutable schema selection BEFORE the durable preparation marker.
	// A crash between key preparation and proposal cannot retarget the stage.
	if retainRebaselineSchemaSelection(dir, cfg, op, target) != nil {
		return errRebaselineSource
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
		return e
	}
	a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if e != nil {
		return e
	}
	attempt, e := resolveRebaselineAttempt(o.state, cfg)
	if e != nil {
		return e
	}
	target := a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema)
	if target != attempt.TargetSchema && (a.RetrySchemaApproval == nil || a.RetrySchemaApproval.TargetSchemaSHA256 != target ||
		attempt.Preparation != nil || attempt.SchemaRetarget != nil || !exactRetrySchemaRetarget(cfg, attempt, *a.RetrySchemaApproval)) {
		return errRebaselineSource
	}
	child, e := ensureRebaselineAttemptChild(dir, attempt.OperationID)
	if e != nil {
		return e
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
			return errRebaselineSource
		}
		attempt, e = resolveRebaselineAttempt(o.state, cfg)
		if e != nil || attempt.OperationID != a.RetrySchemaApproval.OperationID || attempt.TargetSchema != target ||
			attempt.SchemaRetarget == nil || *attempt.SchemaRetarget != *a.RetrySchemaApproval || attempt.Preparation != nil {
			return errRebaselineSource
		}
	}
	if attempt.ContinuationApproval != nil && (a.RetryContinuationApproval == nil || *a.RetryContinuationApproval != *attempt.ContinuationApproval) {
		return errRebaselinePending
	}
	if attempt.SchemaRetarget != nil && (a.RetrySchemaApproval == nil || *a.RetrySchemaApproval != *attempt.SchemaRetarget) {
		return errRebaselineSource
	}
	if attempt.Preparation != nil {
		ref, e := readRebaselineSourceReference(child)
		if e == nil {
			if activateNativeRebaselineSource(ctx, o, dir, meta, node, session, attempt.OperationID, ref.ProposalSHA256) == nil {
				return nil
			}
			complete, cerr := rebaselineSourceCompletedLocally(child, attempt.OperationID, ref.ProposalSHA256)
			if cerr != nil {
				return cerr
			}
			if complete {
				return errRebaselinePending
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		if attempt.Preparation.ExpiresAt <= time.Now().Unix() {
			if e = recoverManagedExpiredRebaseline(ctx, o, dir, child, meta, node, session, cfg, attempt); !errors.Is(e, errRebaselinePending) {
				return e
			}
			next, e := linkedRetryAfterRecovery(ctx, o.state, cfg, attempt)
			if e != nil {
				return e
			}
			if next.ContinuationApproval != nil {
				current, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
				if e != nil || current.RetryContinuationApproval == nil || *current.RetryContinuationApproval != *next.ContinuationApproval || current.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != next.TargetSchema {
					return errRebaselinePending
				}
			}
			nextChild, e := ensureRebaselineAttemptChild(dir, next.OperationID)
			if e != nil {
				return e
			}
			defer nextChild.Close()
			child, attempt = nextChild, next
		}
	}
	if attempt.Preparation == nil {
		// Continue the exact newly linked attempt immediately, or restore
		// its private schema marker after a crash. No old write is reopened.
		if attempt.SchemaRetarget == nil && retainRebaselineSchemaSelection(child, cfg, attempt.OperationID, attempt.TargetSchema) != nil {
			return errRebaselineSource
		}
	}
	if e = runNativeRebaselineSource(ctx, o, dir, meta, node, session, attempt.OperationID, a.WorkspaceRecoveryPublicPath, attempt.TargetSchema, out); e != nil {
		return e
	}
	return errRebaselinePending
}
