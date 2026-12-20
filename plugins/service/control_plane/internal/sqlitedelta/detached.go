package sqlitedelta

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

var (
	ErrDetachedDatabase = errors.New("SQLite replay requires an isolated scalar projection database")
	ErrDetachedConflict = errors.New("SQLite delta conflicts with the detached projection")
)

const detachedSchema = `
CREATE TABLE IF NOT EXISTS main.wick_cp_sqlitedelta_restore_stream(
 id TEXT PRIMARY KEY, scope BLOB NOT NULL, baseline_projection TEXT NOT NULL,
 seq INTEGER NOT NULL DEFAULT 0 CHECK(seq>=0), last_digest TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE IF NOT EXISTS main.wick_cp_sqlitedelta_restore_row(
 stream TEXT NOT NULL, row_id INTEGER NOT NULL CHECK(row_id>0), values_json BLOB NOT NULL,
 PRIMARY KEY(stream,row_id)
) STRICT;`

// BaselineProjectionVerifier independently checks the authenticated baseline,
// recipient, key epoch and exact scalar projection bytes. The payload is NOT
// the initial SQLite image: the verifier must bind it to that verified source.
type BaselineProjectionVerifier func(context.Context, Scope, []byte) error

// DetachedBatchVerifier authenticates the sender, recipient, baseline and
// exact immutable batch metadata/bytes after decrypting them. A SHA-256
// digest alone is not sender or recipient authorization.
type DetachedBatchVerifier func(context.Context, Scope, Batch) error

// RegisterDetachedBaseline initializes only an isolated projection database.
// Rows are already reviewed scalar values, not raw Data Tables or Wick state.
// This prototype accepts at most maxEvents initial rows per stream; a real
// streamed baseline projection needs a separate reviewed importer and fence.
func RegisterDetachedBaseline(ctx context.Context, db *sql.DB, scope Scope, rows []Change, verify BaselineProjectionVerifier) error {
	if db == nil || verify == nil {
		return ErrScope
	}
	scope.Columns = slices.Clone(scope.Columns)
	encoded, err := scopeBytes(scope)
	if err != nil {
		return err
	}
	if len(rows) > maxEvents {
		return ErrBatch
	}
	rows = slices.Clone(rows)
	for _, row := range rows {
		if row.Deleted {
			return ErrBatch
		}
	}
	slices.SortFunc(rows, func(a, b Change) int {
		if a.RowID < b.RowID {
			return -1
		}
		if a.RowID > b.RowID {
			return 1
		}
		return 0
	})
	payload := []byte("[]")
	if len(rows) > 0 {
		payload, err = batchBytes(scope, rows)
		if err != nil {
			return err
		}
		// Detach the exact verified input from the application's maps.
		var detached []Change
		if err := json.Unmarshal(payload, &detached); err != nil {
			return ErrBatch
		}
		rows = detached
	}
	defer clear(payload)
	check := func() error {
		s := scope
		s.Columns = slices.Clone(scope.Columns)
		copy := bytes.Clone(payload)
		defer clear(copy)
		return verify(ctx, s, copy)
	}
	if err := check(); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkDetachedDatabase(ctx, tx, true); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, detachedSchema); err != nil {
		return err
	}
	projection := hashPayload(encoded, payload)
	res, err := tx.ExecContext(ctx, `INSERT INTO main.wick_cp_sqlitedelta_restore_stream(id,scope,baseline_projection)
 VALUES(?,?,?) ON CONFLICT(id) DO NOTHING`, scope.Stream, encoded, projection)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var existing []byte
		var existingProjection string
		if err := tx.QueryRowContext(ctx, `SELECT scope,baseline_projection FROM main.wick_cp_sqlitedelta_restore_stream WHERE id=?`,
			scope.Stream).Scan(&existing, &existingProjection); err != nil {
			return err
		}
		if !bytes.Equal(existing, encoded) || existingProjection != projection {
			return ErrScope
		}
	} else {
		for _, row := range rows {
			b, err := json.Marshal(row.Values)
			if err != nil {
				return ErrBatch
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO main.wick_cp_sqlitedelta_restore_row(stream,row_id,values_json)
 VALUES(?,?,?)`, scope.Stream, row.RowID, b); err != nil {
				return err
			}
		}
	}
	if err := check(); err != nil {
		return err
	}
	return tx.Commit()
}

// ApplyDetached verifies canonical payload and live authority, then applies
// one whole transaction and its receiver cursor atomically. An exact repeat
// of the most recent batch is idempotent. A missing-row tombstone indicates
// divergence and rolls back the whole transaction. This never touches Wick's
// source Data Tables, account state, or active database.
func ApplyDetached(ctx context.Context, db *sql.DB, scope Scope, batch Batch, verify DetachedBatchVerifier) (Receipt, error) {
	bad := Receipt{}
	if db == nil || verify == nil {
		return bad, ErrScope
	}
	scope.Columns = slices.Clone(scope.Columns)
	s, err := scopeBytes(scope)
	if err != nil {
		return bad, err
	}
	if batch.Sequence <= 0 || batch.Sequence > maxSafeCounter || len(batch.Payload) == 0 || len(batch.Payload) > maxBytes {
		return bad, ErrBatch
	}
	batch.Payload = bytes.Clone(batch.Payload)
	defer clear(batch.Payload)
	if hashPayload(s, batch.Payload) != batch.Digest {
		return bad, ErrBatch
	}
	var changes []Change
	if err := json.Unmarshal(batch.Payload, &changes); err != nil {
		return bad, ErrBatch
	}
	canonical, err := batchBytes(scope, changes)
	if err != nil || !bytes.Equal(canonical, batch.Payload) {
		return bad, ErrBatch
	}
	check := func() error {
		s := scope
		s.Columns = slices.Clone(scope.Columns)
		copy := batch
		copy.Payload = bytes.Clone(batch.Payload)
		defer clear(copy.Payload)
		return verify(ctx, s, copy)
	}
	if err := check(); err != nil {
		return bad, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return bad, err
	}
	defer tx.Rollback()
	if err := checkDetachedDatabase(ctx, tx, false); err != nil {
		return bad, err
	}
	var after int64
	var last string
	err = tx.QueryRowContext(ctx, `SELECT seq,last_digest FROM main.wick_cp_sqlitedelta_restore_stream
 WHERE id=? AND scope=?`, scope.Stream, s).Scan(&after, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return bad, ErrScope
	}
	if err != nil {
		return bad, err
	}
	if batch.Sequence == after && batch.Digest == last {
		if err := check(); err != nil {
			return bad, err
		}
		if err := tx.Commit(); err != nil {
			return bad, err
		}
		return detachedReceipt(scope, batch), nil
	}
	if batch.Sequence != after+1 {
		return bad, ErrCursor
	}
	for _, change := range changes {
		if change.Deleted {
			res, err := tx.ExecContext(ctx, `DELETE FROM main.wick_cp_sqlitedelta_restore_row WHERE stream=? AND row_id=?`,
				scope.Stream, change.RowID)
			if err != nil {
				return bad, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return bad, err
			}
			if n != 1 {
				return bad, ErrDetachedConflict
			}
		} else {
			body, err := json.Marshal(change.Values)
			if err != nil {
				return bad, ErrBatch
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO main.wick_cp_sqlitedelta_restore_row(stream,row_id,values_json)
 VALUES(?,?,?) ON CONFLICT(stream,row_id) DO UPDATE SET values_json=excluded.values_json`, scope.Stream, change.RowID, body); err != nil {
				return bad, err
			}
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE main.wick_cp_sqlitedelta_restore_stream
 SET seq=?,last_digest=? WHERE id=? AND scope=? AND seq=?`,
		batch.Sequence, batch.Digest, scope.Stream, s, after)
	if err != nil {
		return bad, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return bad, err
	}
	if n != 1 {
		return bad, ErrCursor
	}
	if err := check(); err != nil {
		return bad, err
	}
	if err := tx.Commit(); err != nil {
		return bad, err
	}
	return detachedReceipt(scope, batch), nil
}

func detachedReceipt(s Scope, b Batch) Receipt {
	return Receipt{Sequence: b.Sequence, Digest: b.Digest, BaselineDigest: s.BaselineDigest, BaselineGeneration: s.BaselineGeneration, KeyEpoch: s.KeyEpoch}
}

func checkDetachedDatabase(ctx context.Context, tx *sql.Tx, allowEmpty bool) error {
	// sqlite_* is reserved by SQLite. No custom tables, views or triggers
	// are allowed to coexist with this deliberately detached projection.
	rs, err := tx.QueryContext(ctx, `SELECT type,name FROM main.sqlite_schema
 WHERE lower(substr(name,1,7))<>'sqlite_' AND type IN('table','view','trigger')`)
	if err != nil {
		return err
	}
	defer rs.Close()
	var count int
	for rs.Next() {
		var typ, name string
		if err := rs.Scan(&typ, &name); err != nil {
			return err
		}
		if typ != "table" || (name != "wick_cp_sqlitedelta_restore_stream" && name != "wick_cp_sqlitedelta_restore_row") {
			return ErrDetachedDatabase
		}
		count++
	}
	if err := rs.Err(); err != nil {
		return err
	}
	if count != 2 && !(allowEmpty && count == 0) {
		return ErrDetachedDatabase
	}
	return nil
}
