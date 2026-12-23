package sqlitedelta

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// InstallDeltaSpool is an explicit migration, never invoked by startup. The
// same durable source database retains sealed head bytes; exact receipt
// acknowledgement prunes them in the same transaction as the source cursor.
func InstallDeltaSpool(ctx context.Context, tx *sql.Tx) error {
	if tx == nil {
		return ErrScope
	}
	if err := durableSpoolTx(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
 CREATE TABLE IF NOT EXISTS main.wick_cp_sqlitedelta_cipher_spool(
 stream TEXT NOT NULL, seq INTEGER NOT NULL CHECK(seq>0),
 scope BLOB NOT NULL, digest TEXT NOT NULL, manifest BLOB NOT NULL,
 cipher BLOB NOT NULL CHECK(length(cipher)>28 AND length(cipher)<=1048604),
 PRIMARY KEY(stream,seq)) STRICT;
 CREATE TRIGGER IF NOT EXISTS wick_cp_sqlitedelta_cipher_prune
 AFTER UPDATE OF ack_seq ON wick_cp_sqlitedelta_stream BEGIN
 DELETE FROM wick_cp_sqlitedelta_cipher_spool WHERE stream=NEW.id AND seq=NEW.ack_seq;
 END;`)
	return err
}

func durableSpoolTx(ctx context.Context, tx *sql.Tx) error {
	var file, mode string
	var sync int
	if err := tx.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&file); err != nil || file == "" {
		return ErrScope
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&mode); err != nil || !(mode == "wal" || mode == "delete" || mode == "truncate" || mode == "persist") {
		return ErrScope
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA main.synchronous").Scan(&sync); err != nil || sync < 2 {
		return ErrScope
	}
	return nil
}

// SQLitePreparedDelta is a local-only exact ciphertext retention adapter for
// EncryptedPublisher. The source writer fence and authorization remain
// independently required. The seal callback is trusted, bounded local crypto;
// it must never perform network I/O in this transaction.
func SQLitePreparedDelta(db *sql.DB) PrepareDelta {
	return func(ctx context.Context, scope Scope, seq int64, digest string, seal func() (EncryptedDelta, error)) (EncryptedDelta, error) {
		bad := EncryptedDelta{}
		if db == nil || seal == nil || seq <= 0 || !digestID.MatchString(digest) {
			return bad, ErrDeltaWire
		}
		canonical, err := scopeBytes(scope)
		if err != nil {
			return bad, err
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return bad, err
		}
		defer tx.Rollback()
		if err := durableSpoolTx(ctx, tx); err != nil {
			return bad, err
		}
		// Only the exact unacknowledged head can be prepared. A stale producer
		// may not create another ciphertext after receipt acceptance.
		var n int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_cp_sqlitedelta_stream s
 JOIN main.wick_cp_sqlitedelta_batch b ON b.stream=s.id AND b.seq=s.ack_seq+1
 WHERE s.id=? AND s.scope=? AND s.baseline=? AND b.seq=? AND b.digest=?`, scope.Stream, canonical, scope.BaselineDigest, seq, digest).Scan(&n)
		if err != nil || n != 1 {
			return bad, ErrCursor
		}
		var m []byte
		var cipher []byte
		err = tx.QueryRowContext(ctx, `SELECT manifest,cipher FROM main.wick_cp_sqlitedelta_cipher_spool
 WHERE stream=? AND seq=? AND scope=? AND digest=?`, scope.Stream, seq, canonical, digest).Scan(&m, &cipher)
		switch {
		case err == nil:
			var d EncryptedDelta
			if json.Unmarshal(m, &d.Manifest) != nil || d.Manifest.Sequence != seq || len(cipher) <= 28 || len(cipher) > maxBytes+28 {
				return bad, ErrDeltaWire
			}
			if _, err := deltaAAD(scope, d.Manifest); err != nil {
				return bad, err
			}
			d.Ciphertext = cipher
			if err := tx.Commit(); err != nil {
				return bad, err
			}
			return d, nil
		case !errors.Is(err, sql.ErrNoRows):
			return bad, err
		}
		// A conflicting existing row must never be replaced or resealed.
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM main.wick_cp_sqlitedelta_cipher_spool WHERE stream=?", scope.Stream).Scan(&n); err != nil || n != 0 {
			return bad, ErrDeltaWire
		}
		d, err := seal()
		if err != nil {
			return bad, err
		}
		if d.Manifest.Sequence != seq || len(d.Ciphertext) <= 28 || len(d.Ciphertext) > maxBytes+28 {
			return bad, ErrDeltaWire
		}
		if _, err := deltaAAD(scope, d.Manifest); err != nil {
			return bad, err
		}
		m, err = json.Marshal(d.Manifest)
		if err != nil {
			return bad, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO main.wick_cp_sqlitedelta_cipher_spool VALUES(?,?,?,?,?,?)", scope.Stream, seq, canonical, digest, m, d.Ciphertext); err != nil {
			return bad, err
		}
		if err := tx.Commit(); err != nil {
			return bad, err
		}
		return d, nil
	}
}

// CheckDeltaSpool verifies the installed local durable spool without writing.
func CheckDeltaSpool(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return ErrScope
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := durableSpoolTx(ctx, tx); err != nil {
		return err
	}
	var n int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.sqlite_master WHERE
 (type='table' AND name='wick_cp_sqlitedelta_cipher_spool') OR
 (type='trigger' AND name='wick_cp_sqlitedelta_cipher_prune')`).Scan(&n)
	if err != nil || n != 2 {
		return ErrScope
	}
	return tx.Commit()
}
