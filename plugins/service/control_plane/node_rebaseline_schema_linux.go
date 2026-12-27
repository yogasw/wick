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

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

const rebaselineSchemaSelectionFile = "rebaseline-schema-selection.json"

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
