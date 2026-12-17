// Package outbox persists only immutable ciphertext references. It does not
// grant sharing rights or call a remote transport.
package outbox

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
)

var ErrGap = errors.New("snapshot generation gap")
var ErrConflict = errors.New("snapshot generation already has another digest")

// Event is the non-secret reference to a ciphertext object.
type Event struct {
	Stream     string
	Generation int64
	Digest     string
}

// Migrate builds a spool on the caller's SQLite DB; runners must opt in.
func Migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS wick_cp_outbox (
			stream TEXT NOT NULL,
			generation INTEGER NOT NULL CHECK (generation > 0),
			digest TEXT NOT NULL,
			published INTEGER NOT NULL DEFAULT 0 CHECK (published IN (0,1)),
			PRIMARY KEY (stream, generation)
		) WITHOUT ROWID`,
		`CREATE INDEX IF NOT EXISTS wick_cp_outbox_pending
		  ON wick_cp_outbox (stream, generation) WHERE published = 0`,
		`CREATE TABLE IF NOT EXISTS wick_cp_checkpoint (
			stream TEXT NOT NULL PRIMARY KEY,
			generation INTEGER NOT NULL CHECK (generation > 0),
			digest TEXT NOT NULL
		) WITHOUT ROWID`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("initialize control-plane spool: %w", err)
		}
	}
	return tx.Commit()
}

func valid(e Event) bool {
	digest, err := hex.DecodeString(e.Digest)
	return e.Stream != "" && len(e.Stream) <= 256 && e.Generation > 0 &&
		err == nil && len(digest) == 32 && e.Digest == hex.EncodeToString(digest)
}

// Enqueue must share the app transaction that records the source-side change.
// The transaction boundary belongs to the caller; on error, roll it back.
func Enqueue(ctx context.Context, tx *sql.Tx, e Event) error {
	if !valid(e) {
		return errors.New("invalid outbox reference")
	}
	var prior string
	err := tx.QueryRowContext(ctx,
		"SELECT digest FROM wick_cp_outbox WHERE stream = ? AND generation = ?",
		e.Stream, e.Generation).Scan(&prior)
	switch {
	case err == nil && prior == e.Digest:
		return nil
	case err == nil:
		return ErrConflict
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	var last int64
	if err := tx.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(generation), 0) FROM wick_cp_outbox WHERE stream = ?",
		e.Stream).Scan(&last); err != nil {
		return err
	}
	if e.Generation-1 != last {
		return ErrGap
	}
	_, err = tx.ExecContext(ctx,
		"INSERT INTO wick_cp_outbox (stream, generation, digest) VALUES (?, ?, ?)",
		e.Stream, e.Generation, e.Digest)
	return err
}

// Next returns the oldest unpublished generation, or sql.ErrNoRows. Senders
// may race; the transport must use digest-based idempotence.
func Next(ctx context.Context, db *sql.DB, stream string) (Event, error) {
	e := Event{Stream: stream}
	err := db.QueryRowContext(ctx,
		"SELECT generation, digest FROM wick_cp_outbox WHERE stream = ? AND published = 0 ORDER BY generation LIMIT 1",
		stream).Scan(&e.Generation, &e.Digest)
	return e, err
}

// Published acknowledges exactly the first pending reference after a verified
// transport receipt. Exact repeated acknowledgment is harmless.
func Published(ctx context.Context, db *sql.DB, e Event) error {
	if !valid(e) {
		return errors.New("invalid publication receipt")
	}
	result, err := db.ExecContext(ctx, `UPDATE wick_cp_outbox SET published = 1
		WHERE stream = ? AND generation = ? AND digest = ?
		  AND (published = 1 OR NOT EXISTS (
			SELECT 1 FROM wick_cp_outbox AS earlier
			WHERE earlier.stream = ? AND earlier.generation < ? AND earlier.published = 0
		  ))`, e.Stream, e.Generation, e.Digest, e.Stream, e.Generation)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("publication receipt does not match the next reference")
	}
	return nil
}

// Apply atomically stores the receiver change and its checkpoint. The caller
// must supply a verified manifest and fully staged snapshot/change. The apply
// callback must only make writes through tx; there is no distributed rollback.
func Apply(ctx context.Context, db *sql.DB, e Event, initialGeneration int64, apply func(*sql.Tx) error) error {
	if !valid(e) || apply == nil || initialGeneration < 1 {
		return errors.New("invalid replay arguments")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := applyNext(ctx, tx, e, initialGeneration, apply); err != nil {
		return err
	}
	return tx.Commit()
}

func applyNext(ctx context.Context, tx *sql.Tx, e Event, initial int64, apply func(*sql.Tx) error) error {
	var last int64
	var digest string
	err := tx.QueryRowContext(ctx,
		"SELECT generation, digest FROM wick_cp_checkpoint WHERE stream = ?",
		e.Stream).Scan(&last, &digest)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if e.Generation != initial {
			return ErrGap
		}
	case err != nil:
		return err
	case e.Generation == last && e.Digest == digest:
		return nil
	case e.Generation <= last:
		return ErrConflict
	case e.Generation-1 != last:
		return ErrGap
	}
	if err := apply(tx); err != nil {
		return fmt.Errorf("apply staged snapshot: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO wick_cp_checkpoint (stream, generation, digest)
		VALUES (?, ?, ?) ON CONFLICT(stream) DO UPDATE SET
		generation = excluded.generation, digest = excluded.digest`,
		e.Stream, e.Generation, e.Digest)
	return err
}
