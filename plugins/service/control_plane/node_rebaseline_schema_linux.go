//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

const rebaselineSchemaSelectionFile = "rebaseline-schema-selection.json"
const rebaselineSchemaRetargetFile = "rebaseline-schema-retarget.json"

// Explicit operator authorization for only this unprepared, authority-linked
// retry. This is not owner proposal approval or permission to move data.
type rebaselineSchemaRetarget struct {
	OperationID                string `json:"operationId"`
	PriorPreparationSHA256     string `json:"priorPreparationSHA256"`
	PreviousTargetSchemaSHA256 string `json:"previousTargetSchemaSHA256"`
	TargetSchemaSHA256         string `json:"targetSchemaSHA256"`
}

func (a rebaselineSchemaRetarget) valid() bool {
	return recoveryFingerprint.MatchString(a.OperationID) &&
		recoveryFingerprint.MatchString(a.PriorPreparationSHA256) &&
		recoveryFingerprint.MatchString(a.PreviousTargetSchemaSHA256) &&
		recoveryFingerprint.MatchString(a.TargetSchemaSHA256) &&
		a.PreviousTargetSchemaSHA256 != a.TargetSchemaSHA256
}

func exactRetrySchemaRetarget(cfg loadedPhysical, attempt rebaselineAttempt, a rebaselineSchemaRetarget) bool {
	if !a.valid() || attempt.Depth < 1 || attempt.PreviousPreparation == nil ||
		a.OperationID != attempt.OperationID || a.PreviousTargetSchemaSHA256 != attempt.TargetSchema ||
		a.TargetSchemaSHA256 == cfg.policy.Source.Capture.ExpectedSchema {
		return false
	}
	raw, e := json.Marshal(*attempt.PreviousPreparation)
	return e == nil && a.PriorPreparationSHA256 == nodeclient.RebaselinePreparationSHA256(raw) &&
		a.OperationID == retryRebaselineOperation(*attempt.PreviousPreparation, a.PriorPreparationSHA256)
}

// The original marker is always retained and still binds the previous target.
// A retarget is read on historical replay, independent of mutable operator
// config, only through the authenticated expired-abandonment link.
func readRebaselineSchemaRetarget(child *os.File, cfg loadedPhysical, attempt rebaselineAttempt) (*rebaselineSchemaRetarget, error) {
	raw, e := nodeRead(filepath.Join(child.Name(), rebaselineSchemaRetargetFile), 8192)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	defer clear(raw)
	var saved rebaselineSchemaRetarget
	if !decodeCanonicalBaseline(raw, &saved) || !exactRetrySchemaRetarget(cfg, attempt, saved) {
		return nil, errRebaselineSource
	}
	if e = verifyOriginalRetrySchemaSelection(child, cfg, attempt); e != nil {
		return nil, e
	}
	return &saved, nil
}

func verifyOriginalRetrySchemaSelection(child *os.File, cfg loadedPhysical, attempt rebaselineAttempt) error {
	raw, e := nodeRead(filepath.Join(child.Name(), rebaselineSchemaSelectionFile), 8192)
	if e != nil {
		return errRebaselineSource
	}
	defer clear(raw)
	want, e := json.Marshal(schemaSelection(cfg, attempt.OperationID, attempt.TargetSchema))
	if e != nil || !bytes.Equal(raw, want) {
		return errRebaselineSource
	}
	return nil
}

func retrySchemaChildUnprepared(child *os.File, cfg loadedPhysical, attempt rebaselineAttempt) error {
	if child == nil || child.Name() != attempt.Directory || attempt.Preparation != nil || attempt.Recovery != nil ||
		verifyOriginalRetrySchemaSelection(child, cfg, attempt) != nil {
		return errRebaselineSource
	}
	return retrySchemaChildEntries(child, false)
}

func retrySchemaChildEntries(child *os.File, recorded bool) error {
	entries, e := os.ReadDir(child.Name())
	want := 1
	if recorded {
		want++
	}
	if e != nil || len(entries) != want {
		return errRebaselineSource
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || (entry.Name() != rebaselineSchemaSelectionFile &&
			(!recorded || entry.Name() != rebaselineSchemaRetargetFile)) {
			return errRebaselineSource
		}
	}
	return nil
}

// Called only under the existing enrolled supervisor lock. No overwrite or
// deletion: nodePublish's hardlink CAS commits one immutable decision. The
// fresh callback checks the actual current catalog and current operator pin.
func recordRetrySchemaRetarget(ctx context.Context, child *os.File, cfg loadedPhysical, attempt rebaselineAttempt,
	approval rebaselineSchemaRetarget, fresh func(context.Context) error) error {
	if ctx.Err() != nil || fresh == nil || !exactRetrySchemaRetarget(cfg, attempt, approval) ||
		retrySchemaChildUnprepared(child, cfg, attempt) != nil {
		return errRebaselineSource
	}
	if fresh(ctx) != nil || ctx.Err() != nil || retrySchemaChildUnprepared(child, cfg, attempt) != nil {
		return errRebaselineSource
	}
	raw, e := json.Marshal(approval)
	if e != nil || nodePublish(child, rebaselineSchemaRetargetFile, raw) != nil {
		return errRebaselineSource
	}
	return nil
}

type rebaselineSchemaSelection struct {
	OperationID                  string `json:"operationId"`
	PriorPhysicalProvisionSHA256 string `json:"priorPhysicalProvisionSHA256"`
	PriorSchemaSHA256            string `json:"priorSchemaSHA256"`
	TargetSchemaSHA256           string `json:"targetSchemaSHA256"`
}

func (a rebaselineSourceAnchor) schemaTarget(old string) string {
	if a.TargetSchemaSHA256 == nil {
		return old
	}
	return *a.TargetSchemaSHA256
}

func rebaselineSchemaTriggerAllowed(old, target string, trigger error) bool {
	if !recoveryFingerprint.MatchString(old) || !recoveryFingerprint.MatchString(target) {
		return false
	}
	if old == target {
		return errors.Is(trigger, sqlitepages.ErrDeltaBudget)
	}
	var drift *sqlitepages.VerifiedSchemaDriftError
	return errors.As(trigger, &drift) && drift != nil && drift.TargetSHA256 == target
}

// Read only the persistent catalog digest, from the same independently
// pinned source inode under the existing coordinated core lifecycle lease.
// mode=ro sees current WAL catalog; immutable=1 would ignore that WAL.
func checkRebaselineSourceSchema(ctx context.Context, p nodeBaselinePolicy, target string) error {
	if !recoveryFingerprint.MatchString(target) {
		return rebaselineStop("rebaseline_target_schema_invalid", "target schema digest is malformed")
	}
	got, e := readRebaselineSourceSchema(ctx, p, func(got string) bool { return got == target })
	if e != nil {
		return e
	}
	if got != target {
		return rebaselineStop("rebaseline_live_schema_mismatch", "live source schema "+got+" differs from attempt target "+target)
	}
	return nil
}

// readRebaselineSourceSchema returns the live catalog digest. keep reports
// whether the digest is acceptable; the source identity is rechecked after
// the read only in that case (a rejected digest is reported as is).
func readRebaselineSourceSchema(ctx context.Context, p nodeBaselinePolicy, keep func(string) bool) (string, error) {
	var got string
	e := withCoordinatedCoreSourceLease(ctx, p, func(c context.Context, recheck func(context.Context) error) error {
		if recheck(c) != nil {
			return rebaselineStop("rebaseline_source_identity_changed", "pinned source inode/owner changed before the schema read")
		}
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(p.Capture.Source), RawQuery: "mode=ro&_pragma=trusted_schema(0)&_pragma=query_only(1)&_pragma=temp_store(2)"}
		db, e := sql.Open("sqlite", u.String())
		if e != nil {
			return rebaselineStop("rebaseline_live_schema_unreadable", "open source read-only failed")
		}
		db.SetMaxOpenConns(1)
		digest, e := snapshot.OfflineSchemaDigest(c, db)
		closeErr := db.Close()
		if e != nil || closeErr != nil {
			return rebaselineStop("rebaseline_live_schema_unreadable", "offline schema digest failed")
		}
		got = digest
		if keep != nil && keep(digest) && recheck(c) != nil {
			return rebaselineStop("rebaseline_source_identity_changed", "pinned source inode/owner changed during the schema read")
		}
		return nil
	})
	if e != nil {
		var stop *rebaselineStopError
		if !errors.As(e, &stop) {
			e = rebaselineStop("rebaseline_source_lease_unavailable", "coordinated core source lease unavailable: "+e.Error())
		}
		return "", e
	}
	return got, nil
}

// rebaselineStopError keeps the existing sentinel (errors.Is still matches
// errRebaselineSource / errRebaselinePending) and adds one exact reason that
// the supervisor logs and rebaseline-status shows as "blocking: <reason>".
type rebaselineStopError struct {
	base   error
	code   string
	detail string
}

func (e *rebaselineStopError) Error() string { return e.code + ": " + e.detail }
func (e *rebaselineStopError) Unwrap() error { return e.base }

func rebaselineStop(code, detail string) error {
	return &rebaselineStopError{base: errRebaselineSource, code: code, detail: detail}
}

func rebaselineWait(code, detail string) error {
	return &rebaselineStopError{base: errRebaselinePending, code: code, detail: detail}
}

// rebaselineStopReason: exact reason text for logs/status. A bare pending
// sentinel after a submitted proposal is the normal wait, not a fault.
func rebaselineStopReason(e error) string {
	var stop *rebaselineStopError
	switch {
	case e == nil:
		return ""
	case errors.As(e, &stop):
		return stop.Error()
	case rebaselineStepCause(e) == errRebaselinePending:
		return "rebaseline_awaiting_approval: proposal submitted; waiting for signed approval, staged validation or activation"
	}
	return "rebaseline_stopped: " + e.Error()
}

// rebaselineStepError names the supervisor step (proposal-submit,
// approval-read, envelope-mirror, staged-capture, ...) an error came from.
// Diagnostic only: the text and sentinel of the cause are unchanged.
type rebaselineStepError struct {
	step string
	err  error
}

func (e *rebaselineStepError) Error() string { return e.err.Error() }
func (e *rebaselineStepError) Unwrap() error { return e.err }

// rebaselineAtStep tags err with step unless an inner step is already named.
func rebaselineAtStep(step string, err error) error {
	var s *rebaselineStepError
	if err == nil || errors.As(err, &s) {
		return err
	}
	return &rebaselineStepError{step: step, err: err}
}

func rebaselineErrorStep(err error) string {
	var s *rebaselineStepError
	if errors.As(err, &s) {
		return s.step
	}
	return ""
}

// rebaselineStepCause strips step tags so a bare sentinel stays recognisable.
func rebaselineStepCause(err error) error {
	for {
		s, ok := err.(*rebaselineStepError)
		if !ok {
			return err
		}
		err = s.err
	}
}

// rebaselineRetrySoon: a transport/timeout/rate-limit failure of the staged
// work, worth another supervisor cycle in one minute. Owner/authority waits
// and refusals are not.
func rebaselineRetrySoon(err error) bool {
	return err != nil && !errors.Is(err, context.Canceled) && nodeclient.RebaselineSourceTransient(err)
}

// rebaselinePollSoon: the staged source is complete and activation now
// progresses on the authority side (validation prepare, validator report,
// activation). Each poll is what queues that work, so poll every minute
// instead of the 15-minute owner-wait cadence. Bounded by the attempt expiry.
func rebaselinePollSoon(err error) bool {
	var stop *rebaselineStopError
	return errors.As(err, &stop) && (stop.code == "rebaseline_awaiting_activation" || stop.code == "rebaseline_release_pending")
}

// autoRetargetRebaselineAttempt: automatic mode only. An unprepared,
// authority-linked retry whose inherited target no longer equals the live
// schema (core upgraded since the target was chosen) records the existing
// immutable retarget decision for the live digest, so no operator pin is
// needed. The same exactRetrySchemaRetarget/recordRetrySchemaRetarget fences
// as the manual path apply; a prepared attempt is never retargeted.
func autoRetargetRebaselineAttempt(ctx context.Context, state string, child *os.File, cfg loadedPhysical, attempt rebaselineAttempt,
	readLive func(context.Context) (string, error), autoOn func() bool) (rebaselineAttempt, error) {
	if attempt.Preparation != nil || attempt.SchemaRetarget != nil {
		return attempt, nil
	}
	live, e := readLive(ctx)
	if e != nil {
		return attempt, e
	}
	if live == attempt.TargetSchema {
		return attempt, nil
	}
	old := cfg.policy.Source.Capture.ExpectedSchema
	if live == old {
		return attempt, rebaselineStop("rebaseline_live_schema_reverted", "live schema "+live+" equals the signed prior schema; attempt target "+attempt.TargetSchema+" cannot be retargeted back")
	}
	if attempt.Depth < 1 || attempt.PreviousPreparation == nil || attempt.ContinuationApproval != nil {
		return attempt, rebaselineStop("rebaseline_live_schema_mismatch", "live schema "+live+" differs from attempt target "+attempt.TargetSchema+"; first/continuation attempt cannot be retargeted, waiting for expiry")
	}
	raw, e := json.Marshal(*attempt.PreviousPreparation)
	if e != nil {
		return attempt, rebaselineStop("rebaseline_auto_retarget_failed", "previous preparation encode failed")
	}
	approval := rebaselineSchemaRetarget{OperationID: attempt.OperationID, PriorPreparationSHA256: nodeclient.RebaselinePreparationSHA256(raw),
		PreviousTargetSchemaSHA256: attempt.TargetSchema, TargetSchemaSHA256: live}
	if !exactRetrySchemaRetarget(cfg, attempt, approval) {
		return attempt, rebaselineStop("rebaseline_auto_retarget_unlinked", "attempt "+attempt.OperationID+" is not the exact retry of its previous preparation")
	}
	if e = recordRetrySchemaRetarget(ctx, child, cfg, attempt, approval, func(c context.Context) error {
		if autoOn == nil || !autoOn() {
			return errRebaselineSource
		}
		if got, e := readLive(c); e != nil || got != live {
			return errRebaselineSource
		}
		return nil
	}); e != nil {
		return attempt, rebaselineStop("rebaseline_auto_retarget_failed", "retarget of unprepared attempt "+attempt.OperationID+" to live schema "+live+" refused (attempt child not unprepared, anchor auto off or schema moved)")
	}
	next, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || next.OperationID != attempt.OperationID || next.TargetSchema != live || next.SchemaRetarget == nil {
		return attempt, rebaselineStop("rebaseline_auto_retarget_failed", "retarget recorded but the attempt chain does not resolve to it")
	}
	return next, nil
}

func schemaSelection(cfg loadedPhysical, op, target string) rebaselineSchemaSelection {
	return rebaselineSchemaSelection{OperationID: op, PriorPhysicalProvisionSHA256: cfg.digest, PriorSchemaSHA256: cfg.policy.Source.Capture.ExpectedSchema, TargetSchemaSHA256: target}
}

// No change to the machine candidate/proposal wire. The old root remains
// independently signed, and the target is independently pinned at both ends.
// The private local record prevents changed anchor retry from retargeting.
func retainRebaselineSchemaSelection(child *os.File, cfg loadedPhysical, op, target string) error {
	if child == nil || !recoveryFingerprint.MatchString(op) || !recoveryFingerprint.MatchString(target) {
		return errRebaselineSource
	}
	want := schemaSelection(cfg, op, target)
	path := filepath.Join(child.Name(), rebaselineSchemaSelectionFile)
	raw, e := nodeRead(path, 8192)
	if e == nil {
		defer clear(raw)
		var old rebaselineSchemaSelection
		if !decodeCanonicalBaseline(raw, &old) || old != want {
			return errRebaselineSource
		}
		return nil
	}
	if !errors.Is(e, os.ErrNotExist) {
		return errRebaselineSource
	}
	if target == want.PriorSchemaSHA256 {
		return nil
	} // backward-compatible same schema
	raw, e = json.Marshal(want)
	if e != nil {
		return errRebaselineSource
	}
	// If a candidate exists from the old schema, don't backfill a different
	// target onto that already retained operation.
	if _, e = os.Lstat(filepath.Join(child.Name(), rebaselinePreparationFile)); !os.IsNotExist(e) {
		return errRebaselineSource
	}
	return nodePublish(child, rebaselineSchemaSelectionFile, raw)
}

func verifyRebaselineSchemaSelection(state string, cfg loadedPhysical, op, target string) error {
	if !canonicalNodePath(state) || !recoveryFingerprint.MatchString(op) || !recoveryFingerprint.MatchString(target) {
		return fmt.Errorf("%w: schema_selection_1", errRebaselineSource)
	}
	want := schemaSelection(cfg, op, target)
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if e == nil && attempt.OperationID == op && attempt.SchemaRetarget != nil {
		if attempt.TargetSchema != target {
			return fmt.Errorf("%w: schema_selection_2", errRebaselineSource)
		}
		// Resolver verified the exact original selection and immutable retarget
		// against the authority-abandoned previous preparation.
		return nil
	}
	selectionPath, e := rebaselineOperationDirectory(state, cfg, op)
	if e != nil {
		return fmt.Errorf("%w: schema_selection_3", errRebaselineSource)
	}
	raw, e := nodeRead(filepath.Join(selectionPath, rebaselineSchemaSelectionFile), 8192)
	if errors.Is(e, os.ErrNotExist) && target == want.PriorSchemaSHA256 {
		return nil
	}
	if e != nil {
		return fmt.Errorf("%w: schema_selection_4", errRebaselineSource)
	}
	defer clear(raw)
	canonical, e := json.Marshal(want)
	if e != nil || !bytes.Equal(raw, canonical) {
		return fmt.Errorf("%w: schema_selection_5", errRebaselineSource)
	}
	return nil
}

// The protected operator grant must remain exact while its specifically
// retargeted child is being prepared/proposed. Later independently linked
// retries inherit the already recorded target, never a different pin.
func rebaselineAnchorMatchesAttempt(state string, cfg loadedPhysical, operationID, target string, anchor rebaselineSourceAnchor) bool {
	if anchor.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != target {
		return false
	}
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if os.IsNotExist(e) {
		return anchor.RetrySchemaApproval == nil
	}
	if e != nil || attempt.OperationID != operationID || attempt.TargetSchema != target {
		return false
	}
	if attempt.ContinuationApproval != nil && (anchor.RetryContinuationApproval == nil || *anchor.RetryContinuationApproval != *attempt.ContinuationApproval) {
		return false
	}
	// Automatic mode: the recorded retarget itself was fenced against the
	// previous authority-abandoned preparation; no manual grant is required.
	return attempt.SchemaRetarget == nil || anchor.AutoRebaseline ||
		(anchor.RetrySchemaApproval != nil && *anchor.RetrySchemaApproval == *attempt.SchemaRetarget)
}
