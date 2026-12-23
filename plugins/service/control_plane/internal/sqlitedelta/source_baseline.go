package sqlitedelta

import (
	"bytes"
	"context"
	"database/sql"
	"slices"
)

// RegisterSourceBaseline verifies the exact bounded, current Data Table
// projection against an independently authenticated receiver baseline receipt
// before enrolling the source. Verification must be local, use the receipt's
// authenticated scope and projection, and recheck independent authority.
// The caller MUST already exclude uncaptured writers, including old binaries
// and metadata changes, through cutover. This helper does not install hooks or
// a durable writer fence, does not publish a baseline, and is not readiness.
func RegisterSourceBaseline(ctx context.Context, db *sql.DB, scope Scope, verify BaselineProjectionVerifier) error {
	if db == nil || verify == nil {
		return ErrScope
	}
	scope.Columns = slices.Clone(scope.Columns)
	if _, err := scopeBytes(scope); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := verifyDataTableSchema(ctx, tx, scope); err != nil {
		return err
	}
	ids, err := sourceBaselineIDs(ctx, tx, scope)
	if err != nil {
		return err
	}
	images, err := dataTableImages(ctx, tx, scope, ids)
	if err != nil {
		return err
	}
	payload := []byte("[]")
	if len(ids) > 0 {
		changes := make([]Change, 0, len(ids))
		for _, id := range ids {
			image, ok := images[id]
			if !ok {
				return ErrSourceShape
			}
			changes = append(changes, Change{RowID: id, Values: image})
		}
		payload, err = batchBytes(scope, changes)
		if err != nil {
			return err
		}
	}
	defer clear(payload)
	check := func() error {
		verifiedScope := scope
		verifiedScope.Columns = slices.Clone(scope.Columns)
		clone := bytes.Clone(payload)
		defer clear(clone)
		return verify(ctx, verifiedScope, clone)
	}
	if err := check(); err != nil {
		return err
	}
	// A write upgrade on a stale SQLite read snapshot must fail, not silently
	// enroll a changed baseline. Neither transaction failure nor receipt
	// mismatch causes a snapshot fallback.
	if err := Register(ctx, tx, scope); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	return tx.Commit()
}

func sourceBaselineIDs(ctx context.Context, tx *sql.Tx, scope Scope) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM main.wick_data_table_rows
 WHERE table_slug COLLATE BINARY=? ORDER BY id LIMIT ?`, scope.Slug, maxEvents+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0, maxEvents)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id <= 0 || len(ids) == maxEvents || (len(ids) > 0 && ids[len(ids)-1] >= id) {
			return nil, ErrBatch
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
