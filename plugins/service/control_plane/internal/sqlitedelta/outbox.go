// Package sqlitedelta is the opt-in SQLite change outbox for explicitly
// reviewed scalar Data Tables. It has no cloud client or snapshot fallback.
package sqlitedelta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
)

const (
	maxEvents       = 128
	maxColumns      = 32
	maxBytes        = 1 << 20
	maxPending      = 1024
	maxPendingBytes = 16 << 20
	maxSafeCounter  = 1<<53 - 1
)

var (
	ErrScope   = errors.New("sqlite delta scope or baseline is not registered")
	ErrBatch   = errors.New("invalid or oversized sqlite delta batch")
	ErrCursor  = errors.New("sqlite delta receipt conflicts with cursor")
	ErrBacklog = errors.New("sqlite delta backlog reached its limit")
	name       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	columnID   = regexp.MustCompile(`^c[1-9][0-9]{0,8}$`)
	digestID   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type Column struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // bool (0/1) or int
}

// Scope binds the exact reviewed producer, receiver, table, schema and
// allowlisted columns. The caller must separately check live owner authorization
// before registration and each publish. Scope is not itself an ACL.
type Scope struct {
	Stream, Workspace, Source, Receiver, Slug, Owner, SchemaDigest string
	BaselineDigest                                                 string
	BaselineGeneration, KeyEpoch                                   uint64
	Columns                                                        []Column
}

type Change struct {
	RowID   int64            `json:"row_id"`
	Deleted bool             `json:"deleted,omitempty"`
	Values  map[string]int64 `json:"values,omitempty"`
}

type Batch struct {
	Sequence int64
	Digest   string
	// Payload is canonical JSON containing only approved scalar columns.
	// It is plaintext and must be sealed by the authenticated transport.
	Payload []byte
}

// Receipt is internal: callers must authenticate the exact scope, sequence
// and digest and verify durable publication before acknowledging.
type Receipt struct {
	Sequence                     int64
	Digest, BaselineDigest       string
	BaselineGeneration, KeyEpoch uint64
}

func (r Receipt) matches(s Scope) bool {
	return r.BaselineDigest == s.BaselineDigest && r.BaselineGeneration == s.BaselineGeneration && r.KeyEpoch == s.KeyEpoch
}

const schema = `
CREATE TABLE IF NOT EXISTS wick_cp_sqlitedelta_stream(
 id TEXT PRIMARY KEY, scope BLOB NOT NULL, baseline TEXT NOT NULL,
 seq INTEGER NOT NULL DEFAULT 0, ack_seq INTEGER NOT NULL DEFAULT 0,
 ack_digest TEXT NOT NULL DEFAULT '', pending_bytes INTEGER NOT NULL DEFAULT 0,
 CHECK(seq >= ack_seq AND ack_seq >= 0 AND pending_bytes >= 0)
) STRICT;
CREATE TABLE IF NOT EXISTS wick_cp_sqlitedelta_batch(
 stream TEXT NOT NULL, seq INTEGER NOT NULL, digest TEXT NOT NULL,
 payload BLOB NOT NULL CHECK(length(payload) <= 1048576), PRIMARY KEY(stream,seq)
) STRICT;
CREATE TRIGGER IF NOT EXISTS wick_cp_sqlitedelta_append
 AFTER INSERT ON wick_cp_sqlitedelta_batch BEGIN
 UPDATE wick_cp_sqlitedelta_stream SET seq=NEW.seq, pending_bytes=pending_bytes+length(NEW.payload) WHERE id=NEW.stream;
 END;
CREATE TRIGGER IF NOT EXISTS wick_cp_sqlitedelta_prune
 AFTER UPDATE OF ack_seq ON wick_cp_sqlitedelta_stream BEGIN
 UPDATE wick_cp_sqlitedelta_stream SET pending_bytes=pending_bytes-(SELECT length(payload)
 FROM wick_cp_sqlitedelta_batch WHERE stream=NEW.id AND seq=NEW.ack_seq) WHERE id=NEW.id;
 DELETE FROM wick_cp_sqlitedelta_batch WHERE stream=NEW.id AND seq=NEW.ack_seq;
 END;`

// Install is an explicit pilot migration. Never call automatically at startup.
func Install(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, schema)
	return err
}

// Register must be called using a baseline verification receipt already bound
// to this exact Scope and established on the receiver. It never replaces a
// live stream and never opens any remote or local user database on its own.
//
// The caller must coordinate the baseline cursor fence with source writers so
// no user-visible changes can fall between baseline capture and enrollment.
func Register(ctx context.Context, tx *sql.Tx, scope Scope) error {
	body, err := scopeBytes(scope)
	if err != nil {
		return ErrScope
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO main.wick_cp_sqlitedelta_stream(id,scope,baseline)
 VALUES(?,?,?) ON CONFLICT(id) DO NOTHING`, scope.Stream, body, scope.BaselineDigest)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	var persisted []byte
	var baseline string
	if err := tx.QueryRowContext(ctx, `SELECT scope,baseline FROM main.wick_cp_sqlitedelta_stream WHERE id=?`, scope.Stream).Scan(&persisted, &baseline); err != nil {
		return err
	}
	if !bytes.Equal(persisted, body) || baseline != scope.BaselineDigest {
		return ErrScope
	}
	return nil
}

// Append records exactly one application source transaction. The future
// Data Table write adapter must call it once using the SAME transaction as
// the source changes, and roll back that transaction if Append fails. Changes
// are complete projected row images or tombstones, never database dumps.
// The insert and cursor allocation are atomic even if the caller handles an
// error before rollback: SQLite executes the increment as a trigger.
func Append(ctx context.Context, tx DataTableMutationTx, scope Scope, changes []Change) error {
	s, err := scopeBytes(scope)
	if err != nil {
		return err
	}
	payload, err := batchBytes(scope, changes)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO main.wick_cp_sqlitedelta_batch(stream,seq,digest,payload)
 SELECT id,seq+1,?,? FROM main.wick_cp_sqlitedelta_stream
 WHERE id=? AND scope=? AND baseline=? AND seq-ack_seq<?
 AND pending_bytes+?<=?`, hashPayload(s, payload), payload, scope.Stream, s, scope.BaselineDigest, maxPending, len(payload), maxPendingBytes)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 1 {
		return err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_cp_sqlitedelta_stream WHERE id=? AND scope=? AND baseline=?`, scope.Stream, s, scope.BaselineDigest).Scan(&exists); err != nil {
		return err
	}
	if exists != 1 {
		return ErrScope
	}
	return ErrBacklog
}

// Next returns only the first unacknowledged transaction. An interrupted
// upload returns the same bytes and cursor after restarting. No pending
// changes returns (nil,nil), never a baseline or full snapshot.
func Next(ctx context.Context, db *sql.DB, scope Scope) (*Batch, error) {
	s, err := scopeBytes(scope)
	if err != nil {
		return nil, err
	}
	var next Batch
	var posted, ack int64
	var digest sql.NullString
	err = db.QueryRowContext(ctx, `SELECT s.seq,s.ack_seq,b.digest,b.payload
 FROM main.wick_cp_sqlitedelta_stream s
 LEFT JOIN main.wick_cp_sqlitedelta_batch b ON b.stream=s.id AND b.seq=s.ack_seq+1
 WHERE s.id=? AND s.scope=? AND s.baseline=?`, scope.Stream, s, scope.BaselineDigest).Scan(&posted, &ack, &digest, &next.Payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrScope
	}
	if err != nil {
		return nil, err
	}
	if !digest.Valid {
		if posted != ack {
			return nil, ErrCursor
		}
		return nil, nil
	}
	if ack >= posted || len(next.Payload) > maxBytes || digest.String != hashPayload(s, next.Payload) {
		return nil, ErrBatch
	}
	var changes []Change
	if err := json.Unmarshal(next.Payload, &changes); err != nil {
		return nil, ErrBatch
	}
	canonical, err := batchBytes(scope, changes)
	if err != nil || !bytes.Equal(canonical, next.Payload) {
		return nil, ErrBatch
	}
	next.Sequence = ack + 1
	next.Digest = digest.String
	return &next, nil
}

// Acknowledge advances only the next exact receipt. The trigger prunes its
// durable batch in the same transaction. An exact retry of the last receipt
// is idempotent. Future, older, mismatched and cross-scope receipts fail closed.
func Acknowledge(ctx context.Context, tx *sql.Tx, scope Scope, receipt Receipt) error {
	s, err := scopeBytes(scope)
	if err != nil {
		return err
	}
	if receipt.Sequence <= 0 || !digestID.MatchString(receipt.Digest) || !receipt.matches(scope) {
		return ErrCursor
	}
	res, err := tx.ExecContext(ctx, `UPDATE main.wick_cp_sqlitedelta_stream
 SET ack_seq=?,ack_digest=?
 WHERE id=? AND scope=? AND baseline=? AND ack_seq+1=? AND EXISTS(
   SELECT 1 FROM main.wick_cp_sqlitedelta_batch b
   WHERE b.stream=wick_cp_sqlitedelta_stream.id AND b.seq=? AND b.digest=?
 )`, receipt.Sequence, receipt.Digest, scope.Stream, s, scope.BaselineDigest, receipt.Sequence, receipt.Sequence, receipt.Digest)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 1 {
		return err
	}
	var ack int64
	var digest string
	err = tx.QueryRowContext(ctx, `SELECT ack_seq,ack_digest FROM main.wick_cp_sqlitedelta_stream WHERE id=? AND scope=? AND baseline=?`, scope.Stream, s, scope.BaselineDigest).Scan(&ack, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrScope
	}
	if err != nil {
		return err
	}
	if ack != receipt.Sequence || digest != receipt.Digest {
		return ErrCursor
	}
	return nil
}

func scopeBytes(s Scope) ([]byte, error) {
	for _, v := range []string{s.Stream, s.Workspace, s.Source, s.Receiver, s.Slug, s.Owner} {
		if !name.MatchString(v) {
			return nil, ErrScope
		}
	}
	if !digestID.MatchString(s.SchemaDigest) || !digestID.MatchString(s.BaselineDigest) ||
		s.BaselineGeneration == 0 || s.BaselineGeneration > maxSafeCounter || s.KeyEpoch == 0 || s.KeyEpoch > maxSafeCounter ||
		len(s.Columns) == 0 || len(s.Columns) > maxColumns {
		return nil, ErrScope
	}
	s.Columns = slices.Clone(s.Columns)
	slices.SortFunc(s.Columns, func(a, b Column) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	for i, c := range s.Columns {
		if !columnID.MatchString(c.ID) || (c.Kind != "int" && c.Kind != "bool") || (i > 0 && c.ID == s.Columns[i-1].ID) {
			return nil, ErrScope
		}
	}
	return json.Marshal(s)
}

func batchBytes(s Scope, changes []Change) ([]byte, error) {
	if len(changes) == 0 || len(changes) > maxEvents {
		return nil, ErrBatch
	}
	seen := make(map[int64]bool, len(changes))
	for _, e := range changes {
		if e.RowID <= 0 || seen[e.RowID] {
			return nil, ErrBatch
		}
		seen[e.RowID] = true
		if e.Deleted {
			if len(e.Values) != 0 {
				return nil, ErrBatch
			}
			continue
		}
		if len(e.Values) != len(s.Columns) {
			return nil, ErrBatch
		}
		for _, col := range s.Columns {
			v, ok := e.Values[col.ID]
			if !ok || (col.Kind == "bool" && v != 0 && v != 1) {
				return nil, ErrBatch
			}
		}
	}
	data, err := json.Marshal(changes)
	if err != nil || len(data) > maxBytes {
		return nil, ErrBatch
	}
	return data, nil
}

func hashPayload(scope, payload []byte) string {
	h := sha256.New()
	h.Write(scope)
	h.Write([]byte{0})
	h.Write(payload)
	return hex.EncodeToString(h.Sum(nil))
}

// Authorizer rechecks live authorization for this specific dataset and
// destination. It must fail closed during policy lookup errors or revocation.
type Authorizer func(context.Context, Scope) error

// Publisher must seal and authenticate the exact scope, sequence and digest,
// publish using an idempotency key scoped to them, and return only a verified
// durable receiver receipt. Neither signature checks nor R2 upload happen
// in this package. A retry after a successful PUT must not publish twice.
type Publisher func(context.Context, Scope, Batch) (Receipt, error)

// RunNext is the native poll/Sync now seam: attempt exactly one pending
// delta transaction, returning false without publishing if there is none.
// The scheduler should serialize calls per stream. A publish or receipt
// failure leaves the batch pending for a bounded retry, with no snapshot path.
func RunNext(ctx context.Context, db *sql.DB, scope Scope, auth Authorizer, publish Publisher) (bool, error) {
	scope.Columns = slices.Clone(scope.Columns)
	clone := func() Scope {
		copy := scope
		copy.Columns = slices.Clone(scope.Columns)
		return copy
	}
	if auth == nil || publish == nil {
		return false, ErrScope
	}
	if err := auth(ctx, clone()); err != nil {
		return false, err
	}
	batch, err := Next(ctx, db, scope)
	if err != nil || batch == nil {
		return false, err
	}
	defer clear(batch.Payload)
	if err := auth(ctx, clone()); err != nil {
		return false, err
	}
	send := *batch
	send.Payload = bytes.Clone(batch.Payload)
	defer clear(send.Payload)
	receipt, err := publish(ctx, clone(), send)
	if err != nil {
		return false, err
	}
	if receipt.Sequence != batch.Sequence || receipt.Digest != batch.Digest || !receipt.matches(scope) {
		return false, ErrCursor
	}
	if err := auth(ctx, clone()); err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := Acknowledge(ctx, tx, scope, receipt); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ValidateScope checks the exact canonical source scope without opening a
// database or granting policy. Used before resolving an authorized source.
func ValidateScope(scope Scope) error {
	_, err := scopeBytes(scope)
	return err
}

// EqualScope compares exact canonical scope identity, not caller claims.
func EqualScope(a, b Scope) bool {
	x, e := scopeBytes(a)
	y, f := scopeBytes(b)
	return e == nil && f == nil && bytes.Equal(x, y)
}
