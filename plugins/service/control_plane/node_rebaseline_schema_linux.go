//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
		return errRebaselineSource
	}
	return withCoordinatedCoreSourceLease(ctx, p, func(c context.Context, recheck func(context.Context) error) error {
		if recheck(c) != nil {
			return errRebaselineSource
		}
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(p.Capture.Source), RawQuery: "mode=ro&_pragma=trusted_schema(0)&_pragma=query_only(1)&_pragma=temp_store(2)"}
		db, e := sql.Open("sqlite", u.String())
		if e != nil {
			return errRebaselineSource
		}
		db.SetMaxOpenConns(1)
		got, e := snapshot.OfflineSchemaDigest(c, db)
		closeErr := db.Close()
		if e != nil || closeErr != nil || got != target || recheck(c) != nil {
			return errRebaselineSource
		}
		return nil
	})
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
		return errRebaselineSource
	}
	want := schemaSelection(cfg, op, target)
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if e == nil && attempt.OperationID == op && attempt.SchemaRetarget != nil {
		if attempt.TargetSchema != target {
			return errRebaselineSource
		}
		// Resolver verified the exact original selection and immutable retarget
		// against the authority-abandoned previous preparation.
		return nil
	}
	selectionPath, e := rebaselineOperationDirectory(state, cfg, op)
	if e != nil {
		return errRebaselineSource
	}
	raw, e := nodeRead(filepath.Join(selectionPath, rebaselineSchemaSelectionFile), 8192)
	if errors.Is(e, os.ErrNotExist) && target == want.PriorSchemaSHA256 {
		return nil
	}
	if e != nil {
		return errRebaselineSource
	}
	defer clear(raw)
	canonical, e := json.Marshal(want)
	if e != nil || !bytes.Equal(raw, canonical) {
		return errRebaselineSource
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
	return attempt.SchemaRetarget == nil || (anchor.RetrySchemaApproval != nil && *anchor.RetrySchemaApproval == *attempt.SchemaRetarget)
}
