//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

const rebaselineExpiredRecoveryFile = "rebaseline-expired-recovery.json"
const maxRebaselineRetryAttempts = 4

// A recovery record is immutable, scoped to the old preparation and retained
// under that attempt's child. The next ID is deterministic and distinct.
// The initial top-level preparation is never removed: it is the durable
// physical/Join write fence throughout recovery and crash replay.
type rebaselineExpiredRecoveryRecord struct {
	Decision           nodeclient.RebaselineExpiredRecovery `json:"decision"`
	TargetSchemaSHA256 string                               `json:"targetSchemaSHA256"`
	NextOperationID    string                               `json:"nextOperationId,omitempty"`
	// SignedRelease marks an authority abandonment of an expired auto-signed
	// attempt that holds local signed/staged evidence (auto mode only).
	SignedRelease bool `json:"signedRelease,omitempty"`
}

// Root-owned local opt-in references an independently owner-passkey issued
// one-use authority grant. It is never itself authority.
type rebaselineContinuationApproval struct {
	OperationID                string `json:"operationId"`
	PreparationSHA256          string `json:"preparationSHA256"`
	ContinuationGrantSHA256    string `json:"continuationGrantSHA256"`
	ContinuationGrantExpiresAt int64  `json:"continuationGrantExpiresAt"`
	TargetSchemaSHA256         string `json:"targetSchemaSHA256"`
}

func (a rebaselineContinuationApproval) valid() bool {
	return recoveryFingerprint.MatchString(a.OperationID) && recoveryFingerprint.MatchString(a.PreparationSHA256) && recoveryFingerprint.MatchString(a.ContinuationGrantSHA256) && a.ContinuationGrantExpiresAt > 0 && a.ContinuationGrantExpiresAt <= 0xffffffff && recoveryFingerprint.MatchString(a.TargetSchemaSHA256)
}
func continuationApprovalFor(p rebaselinePreparation, target, grant string, expiry int64) (rebaselineContinuationApproval, error) {
	raw, e := json.Marshal(p)
	if e != nil {
		return rebaselineContinuationApproval{}, e
	}
	a := rebaselineContinuationApproval{p.OperationID, nodeclient.RebaselinePreparationSHA256(raw), grant, expiry, target}
	if !a.valid() {
		return rebaselineContinuationApproval{}, errRebaselineSource
	}
	return a, nil
}

// A durable request witness is not a grant. It only permits a short bounded
// replay of an already requested grant after expiry; the authority must never
// consume an expired unused grant, only replay its exact consumed archive.
const continuationRequestFile = "rebaseline-continuation-request.json"
const continuationReplayGraceSeconds = 300

func continuationRequestReady(child *os.File, want rebaselineContinuationApproval, now int64) error {
	if child == nil || !want.valid() || now <= 0 {
		return errRebaselinePending
	}
	raw, e := json.Marshal(want)
	if e != nil {
		return e
	}
	saved, e := nodeRead(filepath.Join(child.Name(), continuationRequestFile), 8192)
	if e == nil {
		defer clear(saved)
		var old rebaselineContinuationApproval
		if !decodeCanonicalBaseline(saved, &old) || old != want || now >= want.ContinuationGrantExpiresAt+continuationReplayGraceSeconds {
			return errRebaselinePending
		}
		return nil
	}
	if !os.IsNotExist(e) || now >= want.ContinuationGrantExpiresAt {
		return errRebaselinePending
	}
	return nodePublish(child, continuationRequestFile, raw)
}
func continuationRebaselineOperation(p rebaselinePreparation, digest, grant string) string {
	return provisioningHash([]byte("wick/control-plane-rebaseline-native-continuation/v1\x00" + p.OperationID + "\x00" + digest + "\x00" + grant))
}

type rebaselineAttempt struct {
	OperationID          string
	Directory            string
	TargetSchema         string
	Preparation          *rebaselinePreparation
	PreviousPreparation  *rebaselinePreparation
	Recovery             *rebaselineExpiredRecoveryRecord
	SchemaRetarget       *rebaselineSchemaRetarget
	ContinuationApproval *rebaselineContinuationApproval
	Depth                int
}

func retryRebaselineOperation(p rebaselinePreparation, digest string) string {
	return provisioningHash([]byte("wick/control-plane-rebaseline-native-retry/v1\x00" + p.OperationID + "\x00" + digest))
}

func readAttemptPreparation(path string, cfg loadedPhysical) (rebaselinePreparation, error) {
	var p rebaselinePreparation
	raw, e := nodeRead(filepath.Join(path, rebaselinePreparationFile), 32<<10)
	if e != nil {
		return p, e
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &p) || p.Format != rebaselinePreparationFormat ||
		!recoveryFingerprint.MatchString(p.OperationID) || p.Workspace != cfg.root.Workspace ||
		p.NodeID != cfg.root.NodeID || p.GraphID != cfg.root.GraphID ||
		p.PriorManifestSHA256 != cfg.policy.Remote.BaselineManifestSHA256 ||
		p.PriorPhysicalProvisionSHA256 != cfg.digest || p.PriorChain != cfg.policy.Remote.Chain ||
		p.IssuedAt <= 0 || p.ExpiresAt <= p.IssuedAt ||
		p.ExpiresAt > cfg.policy.Remote.ExpiresAt ||
		p.ExpiresAt-p.IssuedAt > snapshotstream.StagedBaselineWindowMaxSeconds {
		return p, errRebaselineSource
	}
	return p, nil
}

func readAttemptSchema(path string, cfg loadedPhysical, op string) (string, error) {
	old := cfg.policy.Source.Capture.ExpectedSchema
	raw, e := nodeRead(filepath.Join(path, rebaselineSchemaSelectionFile), 8192)
	if os.IsNotExist(e) {
		return old, nil
	}
	if e != nil {
		return "", e
	}
	defer clear(raw)
	var saved rebaselineSchemaSelection
	if !decodeCanonicalBaseline(raw, &saved) || !recoveryFingerprint.MatchString(saved.TargetSchemaSHA256) ||
		saved != schemaSelection(cfg, op, saved.TargetSchemaSHA256) {
		return "", errRebaselineSource
	}
	return saved.TargetSchemaSHA256, nil
}

func validateExpiredRecovery(record rebaselineExpiredRecoveryRecord, p rebaselinePreparation, target string) bool {
	raw, e := json.Marshal(p)
	if e != nil {
		return false
	}
	digest := nodeclient.RebaselinePreparationSHA256(raw)
	d := record.Decision
	if record.TargetSchemaSHA256 != target || !recoveryFingerprint.MatchString(target) ||
		d.OperationID != p.OperationID || d.PreparationSHA256 != digest ||
		(d.ProposalSHA256 != "" && !recoveryFingerprint.MatchString(d.ProposalSHA256)) {
		return false
	}
	if d.ContinuationGrantSHA256 != "" && (!recoveryFingerprint.MatchString(d.ContinuationGrantSHA256) || !recoveryFingerprint.MatchString(d.ProposalSHA256) || d.ContinuationGrantExpiresAt <= 0 || d.ContinuationGrantExpiresAt > 0xffffffff) {
		return false
	}
	if record.SignedRelease && (d.Status != "expired-unsigned-abandoned" || d.ContinuationGrantSHA256 != "") {
		return false
	}
	if d.ContinuationGrantSHA256 == "" && d.ContinuationGrantExpiresAt != 0 {
		return false
	}
	switch d.Status {
	case "retained":
		return d.ProposalSHA256 != "" && record.NextOperationID == ""
	case "expired-unsigned-abandoned":
		want := retryRebaselineOperation(p, digest)
		if d.ContinuationGrantSHA256 != "" {
			want = continuationRebaselineOperation(p, digest, d.ContinuationGrantSHA256)
		}
		return record.NextOperationID == want && want != p.OperationID
	}
	return false
}

func readExpiredRecovery(dir *os.File, p rebaselinePreparation, target string) (*rebaselineExpiredRecoveryRecord, error) {
	raw, e := nodeRead(filepath.Join(dir.Name(), rebaselineExpiredRecoveryFile), 8192)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	defer clear(raw)
	var r rebaselineExpiredRecoveryRecord
	if !decodeCanonicalBaseline(raw, &r) || !validateExpiredRecovery(r, p, target) {
		return nil, errRebaselineSource
	}
	return &r, nil
}

// resolveRebaselineAttempt follows only exact authority-confirmed immutable
// recovery links. A missing next directory/preparation is a resumable pending
// selection, not permission to fall back to the original physical root.
func resolveRebaselineAttempt(state string, cfg loadedPhysical) (rebaselineAttempt, error) {
	p, e := readAttemptPreparation(state, cfg)
	if e != nil {
		return rebaselineAttempt{}, e
	}
	target, e := readAttemptSchema(state, cfg, p.OperationID)
	if e != nil {
		return rebaselineAttempt{}, e
	}
	current := rebaselineAttempt{OperationID: p.OperationID, Directory: state, TargetSchema: target, Preparation: &p}
	for {
		childPath := filepath.Join(state, "rebaseline-"+current.OperationID)
		if _, e = os.Lstat(childPath); os.IsNotExist(e) {
			return current, nil
		} else if e != nil {
			return rebaselineAttempt{}, e
		}
		child, e := openNodeStateDirectory(childPath)
		if e != nil {
			return rebaselineAttempt{}, e
		}
		r, e := readExpiredRecovery(child, *current.Preparation, current.TargetSchema)
		if e == nil && r != nil && r.Decision.Status == "expired-unsigned-abandoned" {
			if r.SignedRelease && r.Decision.ContinuationGrantSHA256 == "" {
				// Authority-released signed attempt: a local activation
				// selector for it still forbids moving on.
				if rebaselineActivatedLocally(state, current.OperationID) {
					e = errRebaselinePending
				}
			} else {
				e = checkUnsignedRebaselineChild(child)
			}
			if e == nil {
				ref, re := readRebaselineSourceReference(child)
				if re == nil && ref.ProposalSHA256 != r.Decision.ProposalSHA256 {
					e = errRebaselineSource
				} else if re != nil && !os.IsNotExist(re) {
					e = re
				}
			}
		}
		child.Close()
		if e != nil {
			return rebaselineAttempt{}, e
		}
		current.Recovery = r
		if r != nil && r.Decision.ContinuationGrantSHA256 != "" && current.Depth != maxRebaselineRetryAttempts {
			return rebaselineAttempt{}, errRebaselinePending
		}
		if r == nil || r.Decision.Status == "retained" {
			return current, nil
		}
		var continuation *rebaselineContinuationApproval
		if r.Decision.ContinuationGrantSHA256 != "" {
			if current.Depth != maxRebaselineRetryAttempts {
				return rebaselineAttempt{}, errRebaselinePending
			}
			a, e := continuationApprovalFor(*current.Preparation, current.TargetSchema, r.Decision.ContinuationGrantSHA256, r.Decision.ContinuationGrantExpiresAt)
			if e != nil {
				return rebaselineAttempt{}, e
			}
			continuation = &a
		} else if rebaselineRetryLimited(current.Depth, rebaselineAutoConfigured()) {
			return rebaselineAttempt{}, errRebaselinePending
		}
		nextPath := filepath.Join(state, "rebaseline-"+r.NextOperationID)
		next := rebaselineAttempt{OperationID: r.NextOperationID, Directory: nextPath, TargetSchema: current.TargetSchema, Depth: current.Depth + 1, PreviousPreparation: current.Preparation, ContinuationApproval: continuation}
		if _, e = os.Lstat(nextPath); os.IsNotExist(e) {
			return next, nil
		} else if e != nil {
			return rebaselineAttempt{}, e
		}
		nextDir, e := openNodeStateDirectory(nextPath)
		if e != nil {
			return rebaselineAttempt{}, e
		}
		retarget, e := readRebaselineSchemaRetarget(nextDir, cfg, next)
		if e != nil {
			nextDir.Close()
			return rebaselineAttempt{}, e
		}
		if retarget != nil {
			next.SchemaRetarget = retarget
			next.TargetSchema = retarget.TargetSchemaSHA256
		}
		fresh, e := readAttemptPreparation(nextDir.Name(), cfg)
		if os.IsNotExist(e) && retarget != nil {
			if e2 := retrySchemaChildEntries(nextDir, true); e2 != nil {
				nextDir.Close()
				return rebaselineAttempt{}, e2
			}
		}
		nextDir.Close()
		if os.IsNotExist(e) {
			return next, nil
		}
		if e != nil || fresh.OperationID != next.OperationID {
			return rebaselineAttempt{}, errRebaselineSource
		}
		freshTarget, e := readAttemptSchema(nextPath, cfg, next.OperationID)
		if e != nil || freshTarget != current.TargetSchema {
			return rebaselineAttempt{}, errRebaselineSource
		}
		// Old chain, head and cryptographic/schema pins cannot be silently
		// replaced by a newly selected snapshot in the retry chain.
		prior := current.Preparation
		if fresh.PriorHead != prior.PriorHead || fresh.PriorChain != prior.PriorChain ||
			fresh.LocalRecoveryFingerprint != prior.LocalRecoveryFingerprint ||
			fresh.WorkspaceRecoveryFingerprint != prior.WorkspaceRecoveryFingerprint ||
			fresh.KeyEpoch != prior.KeyEpoch || fresh.DeltaKeyEpoch != prior.DeltaKeyEpoch ||
			fresh.PolicyEpoch != prior.PolicyEpoch || fresh.IssuedAt < prior.ExpiresAt {
			return rebaselineAttempt{}, errRebaselineSource
		}
		next.Preparation = &fresh
		current = next
	}
}

// For the first attempt the legacy files remain at the device root. Every
// subsequent attempt must be the current linked selection, and writes only
// its owned operation child.
func rebaselineOperationDirectory(state string, cfg loadedPhysical, op string) (string, error) {
	if !recoveryFingerprint.MatchString(op) {
		return "", errRebaselineSource
	}
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if os.IsNotExist(e) {
		return state, nil
	}
	if e != nil {
		return "", fmt.Errorf("%w: attempt_chain: %v", errRebaselineSource, e)
	}
	if attempt.OperationID != op {
		// After activation the retry chain may be rooted at a superseded
		// preparation whose walk no longer reaches the activated attempt.
		// The locally activated attempt keeps its own preparation in its
		// directory; every field is still verified against the proposal.
		if dir := filepath.Join(state, "rebaseline-"+op); rebaselineActivatedLocally(state, op) {
			if _, se := os.Lstat(filepath.Join(dir, rebaselinePreparationFile)); se == nil {
				return dir, nil
			}
		}
		return "", fmt.Errorf("%w: attempt_chain_head %.12s != %.12s", errRebaselineSource, attempt.OperationID, op)
	}
	return attempt.Directory, nil
}

func ensureRebaselineAttemptChild(parent *os.File, op string) (*os.File, error) {
	if parent == nil || !recoveryFingerprint.MatchString(op) {
		return nil, errRebaselineSource
	}
	path := filepath.Join(parent.Name(), "rebaseline-"+op)
	if e := os.Mkdir(path, 0700); e != nil && !os.IsExist(e) {
		return nil, e
	}
	child, e := openNodeStateDirectory(path)
	if e != nil {
		return nil, e
	}
	if e = parent.Sync(); e != nil {
		child.Close()
		return nil, e
	}
	return child, nil
}

type expiredRecoveryRead func(context.Context, []byte) (nodeclient.RebaselineExpiredRecovery, error)

// recordExpiredRecovery is invoked under the existing outer enrolled lock
// after validating the current original physical provisioning and head.
// Once recorded, retries never repeat an abandonment or invent a new ID.
func checkUnsignedRebaselineChild(child *os.File) error {
	for _, name := range []string{productionBundleFile, physicalLocalFile, rebaselineSourceCompletedFile} {
		if _, e := os.Lstat(filepath.Join(child.Name(), name)); !os.IsNotExist(e) {
			return errRebaselinePending
		}
	}
	return nil
}

func recordExpiredRecovery(ctx context.Context, child *os.File, p rebaselinePreparation, target string,
	recover expiredRecoveryRead, now int64) (*rebaselineExpiredRecoveryRecord, error) {
	return recordExpiredRecoveryGrant(ctx, child, p, target, "", recover, now)
}
func recordExpiredRecoveryGrant(ctx context.Context, child *os.File, p rebaselinePreparation, target, grant string, recover expiredRecoveryRead, now int64) (*rebaselineExpiredRecoveryRecord, error) {
	return recordExpiredRecoveryMode(ctx, child, p, target, grant, recover, now, false)
}

// recordExpiredRecoveryMode: allowSigned (automatic mode, no continuation
// grant, no local activation selector for this operation) lets an expired
// attempt that already holds a signed/staged package ask the authority, which
// releases it only for an expired auto-signed approval whose activation never
// started. A recorded "retained" answer is asked again in that mode; an
// abandonment, once recorded, is never repeated.
func recordExpiredRecoveryMode(ctx context.Context, child *os.File, p rebaselinePreparation, target, grant string, recover expiredRecoveryRead, now int64, allowSigned bool) (*rebaselineExpiredRecoveryRecord, error) {
	if child == nil || recover == nil || ctx.Err() != nil || now < p.ExpiresAt {
		return nil, errRebaselineSource
	}
	var retainedPrior *rebaselineExpiredRecoveryRecord
	if prior, e := readExpiredRecovery(child, p, target); e != nil || prior != nil {
		if prior != nil && prior.Decision.ContinuationGrantSHA256 != grant {
			return nil, errRebaselineSource
		}
		if !(allowSigned && e == nil && prior.Decision.Status == "retained" && grant == "") {
			return prior, e
		}
		retainedPrior = prior
	}
	// A locally retained signed package is evidence against an unsigned
	// abandonment. Its exact reference remains eligible for activation;
	// never ask to abandon it merely because the local approval expired.
	if !allowSigned {
		if e := checkUnsignedRebaselineChild(child); e != nil {
			return nil, e
		}
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return nil, e
	}
	result, e := recover(ctx, raw)
	if e != nil || ctx.Err() != nil || result.ContinuationGrantSHA256 != grant {
		return nil, errRebaselineSource
	}
	r := rebaselineExpiredRecoveryRecord{Decision: result, TargetSchemaSHA256: target}
	if result.Status == "expired-unsigned-abandoned" {
		r.NextOperationID = retryRebaselineOperation(p, nodeclient.RebaselinePreparationSHA256(raw))
		if grant != "" {
			r.NextOperationID = continuationRebaselineOperation(p, nodeclient.RebaselinePreparationSHA256(raw), grant)
		}
		// A local signed owner package or activation/capture completion
		// contradicts abandonment even if a remote response says otherwise
		// (except the authority's auto-signed never-activated release).
		if ce := checkUnsignedRebaselineChild(child); ce != nil {
			if !allowSigned || grant != "" {
				return nil, ce
			}
			r.SignedRelease = true
		}
	}
	ref, e := readRebaselineSourceReference(child)
	if e == nil {
		if result.ProposalSHA256 != ref.ProposalSHA256 {
			return nil, errRebaselineSource
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if !validateExpiredRecovery(r, p, target) {
		return nil, errRebaselineSource
	}
	body, e := json.Marshal(r)
	if e != nil {
		return nil, e
	}
	if retainedPrior != nil {
		if r.Decision == retainedPrior.Decision {
			return retainedPrior, nil
		}
		// Only a re-asked "retained" record is ever replaced. A crash here
		// leaves no record; the next tick asks again and the authority
		// replays its archived disposition.
		if e = os.Remove(filepath.Join(child.Name(), rebaselineExpiredRecoveryFile)); e != nil && !os.IsNotExist(e) {
			return nil, e
		}
	}
	if e = nodePublish(child, rebaselineExpiredRecoveryFile, body); e != nil {
		return nil, e
	}
	return &r, nil
}

func verifyExpiredPreparationHead(ctx context.Context, session *nodeclient.Session, cfg loadedPhysical, p rebaselinePreparation) error {
	c := cfg.policy.Remote.Chain
	t, e := nodeclient.NewPhysicalDeltaTransport(session, sqlitepages.PhysicalWirePolicy{GraphID: c.GraphID, Epoch: c.PolicyEpoch}, cfg.receipt)
	if e != nil {
		return errRebaselineSource
	}
	head, e := t.Status(ctx, physicalScope(c))
	if e != nil || head != p.PriorHead {
		return errRebaselineSource
	}
	return nil
}

func recoverManagedExpiredRebaseline(ctx context.Context, o nodeOptions, dir, child *os.File, meta nodePinned, node string,
	session *nodeclient.Session, cfg loadedPhysical, attempt rebaselineAttempt) error {
	p := attempt.Preparation
	if p == nil || time.Now().Unix() < p.ExpiresAt {
		return errRebaselineSource
	}
	r := attempt.Recovery
	allowSigned := rebaselineAutoConfigured() && !rebaselineActivatedLocally(o.state, p.OperationID)
	if r == nil || allowSigned && r.Decision.Status == "retained" && r.Decision.ContinuationGrantSHA256 == "" {
		grant := ""
		var localApproval *rebaselineContinuationApproval
		if rebaselineRetryLimited(attempt.Depth, rebaselineAutoConfigured()) {
			if attempt.Depth != maxRebaselineRetryAttempts {
				return errRebaselinePending
			}
			a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
			if e != nil || a.RetryContinuationApproval == nil || a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != attempt.TargetSchema {
				return errRebaselinePending
			}
			want, e := continuationApprovalFor(*p, attempt.TargetSchema, a.RetryContinuationApproval.ContinuationGrantSHA256, a.RetryContinuationApproval.ContinuationGrantExpiresAt)
			if e != nil || *a.RetryContinuationApproval != want || time.Now().Unix() >= want.ContinuationGrantExpiresAt+continuationReplayGraceSeconds {
				return errRebaselinePending
			}
			if checkRebaselineSourceSchema(ctx, cfg.policy.Source, attempt.TargetSchema) != nil {
				return errRebaselineSource
			}
			localApproval = &want
			grant = want.ContinuationGrantSHA256
		}
		if e := verifyExpiredPreparationHead(ctx, session, cfg, *p); e != nil {
			return e
		}
		fresh, e := loadOriginalPhysicalProvision(o, dir, meta, node)
		if e != nil || fresh.digest != cfg.digest {
			return errRebaselineSource
		}
		recover := session.RecoverExpiredRebaselineSource
		if localApproval != nil {
			a, e := readRebaselineSourceAnchor(o, fresh, rebaselineSourceAnchorPath)
			if e != nil || a.RetryContinuationApproval == nil || *a.RetryContinuationApproval != *localApproval || a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != attempt.TargetSchema {
				return errRebaselinePending
			}
			if checkUnsignedRebaselineChild(child) != nil {
				return errRebaselinePending
			}
			if continuationRequestReady(child, *localApproval, time.Now().Unix()) != nil {
				return errRebaselinePending
			}
			recover = func(c context.Context, raw []byte) (nodeclient.RebaselineExpiredRecovery, error) {
				result, e := session.RecoverRebaselineContinuation(c, raw, grant)
				if e != nil || result.ContinuationGrantExpiresAt != localApproval.ContinuationGrantExpiresAt {
					return nodeclient.RebaselineExpiredRecovery{}, errRebaselineSource
				}
				return result, nil
			}
		}
		r, e = recordExpiredRecoveryMode(ctx, child, *p, attempt.TargetSchema, grant, recover, time.Now().Unix(), allowSigned)
		if e != nil {
			return e
		}
		if localApproval != nil {
			a, e := readRebaselineSourceAnchor(o, fresh, rebaselineSourceAnchorPath)
			if e != nil || a.RetryContinuationApproval == nil || *a.RetryContinuationApproval != *localApproval || a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != attempt.TargetSchema {
				return errRebaselinePending
			}
		}
	}
	if r.Decision.Status == "retained" {
		ref, e := readRebaselineSourceReference(child)
		if os.IsNotExist(e) {
			raw, e := json.Marshal(nodeclient.RebaselineSourceProposalResult{ProposalSHA256: r.Decision.ProposalSHA256, Status: "awaiting-owner"})
			if e != nil || nodePublish(child, rebaselineSourceProposalFile, raw) != nil {
				return errRebaselineSource
			}
		} else if e != nil || ref.ProposalSHA256 != r.Decision.ProposalSHA256 {
			return errRebaselineSource
		}
	}
	// The next managed cycle attempts activation of a retained operation,
	// or creates the newly linked attempt. Old writes never resume.
	return errRebaselinePending
}

// linkedRetryAfterRecovery permits the same supervisor tick to continue only
// one exact durable unsigned-abandonment link. No recursion, retry loop or
// locally inferred owner approval is introduced by this latency optimization.
func linkedRetryAfterRecovery(ctx context.Context, state string, cfg loadedPhysical, old rebaselineAttempt) (rebaselineAttempt, error) {
	if ctx.Err() != nil || old.Preparation == nil {
		return rebaselineAttempt{}, errRebaselinePending
	}
	next, e := resolveRebaselineAttempt(state, cfg)
	if e != nil {
		return rebaselineAttempt{}, e
	}
	if next.OperationID == old.OperationID || next.Preparation != nil || next.PreviousPreparation == nil ||
		*next.PreviousPreparation != *old.Preparation || next.Depth != old.Depth+1 ||
		next.TargetSchema != old.TargetSchema {
		return rebaselineAttempt{}, errRebaselinePending
	}
	return next, nil
}

// rebaselineActivatedLocally is conservative: any unreadable active selector,
// or one naming this operation, counts as activated (never released).
func rebaselineActivatedLocally(state, op string) bool {
	raw, e := nodeRead(filepath.Join(state, rebaselineActiveFile), rebaselineActiveLimit)
	if os.IsNotExist(e) {
		return false
	}
	if e != nil {
		return true
	}
	defer clear(raw)
	return bytes.Contains(raw, []byte(op))
}
