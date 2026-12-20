package portability

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

func TestCommitRefreshReauthorizationAtomicWithSyntheticProvider(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reauthorization.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
	CREATE TABLE fixture_lineage(id TEXT PRIMARY KEY,node TEXT,fence INTEGER,revoked INTEGER);
	CREATE TABLE fixture_credential(lineage TEXT PRIMARY KEY,receipt BLOB);
	CREATE TABLE fixture_proof(old TEXT,new TEXT,confirmed INTEGER);
	INSERT INTO fixture_lineage VALUES ('old','source',1,0);
	INSERT INTO fixture_proof VALUES ('old','new',0);`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	r := RefreshReauthorizationRequest{PreviousLineage: "old", PreviousNode: "source", PreviousFence: 1, NextLineage: "new", NextNode: "destination"}
	failStore := false
	hooks := ReauthorizationSQLiteHooks{
		Load: func(ctx context.Context, tx *sql.Tx, id string) (RefreshState, error) {
			var s RefreshState
			err := tx.QueryRowContext(ctx, "SELECT id,node,fence,revoked FROM fixture_lineage WHERE id=?", id).Scan(&s.LineageID, &s.OwnerNode, &s.Fence, &s.Revoked)
			s.Current = &RefreshAttempt{Fence: s.Fence, Deadline: now.Add(-time.Second), CredentialVersion: 1}
			return s, err
		},
		Verify: func(ctx context.Context, tx *sql.Tx, r RefreshReauthorizationRequest) error {
			// Synthetic authoritative record, not a proof accepted from the caller.
			var ok bool
			err := tx.QueryRowContext(ctx, "SELECT confirmed FROM fixture_proof WHERE old=? AND new=?", r.PreviousLineage, r.NextLineage).Scan(&ok)
			if err != nil || !ok {
				return ErrOwnerReauthorization
			}
			return nil
		},
		Store: func(ctx context.Context, tx *sql.Tx, old, tombstone, next RefreshState) error {
			res, err := tx.ExecContext(ctx, "UPDATE fixture_lineage SET revoked=? WHERE id=? AND fence=? AND revoked=0", tombstone.Revoked, old.LineageID, old.Fence)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil || n != 1 {
				return ErrReauthorizationTransaction
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO fixture_lineage VALUES(?,?,0,0)", next.LineageID, next.OwnerNode); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO fixture_credential VALUES(?,?)", next.LineageID, []byte("synthetic-sealed-receipt")); err != nil {
				return err
			}
			if failStore {
				return ErrReauthorizationTransaction
			}
			return nil
		},
	}
	commit := func(enabled bool) error { return CommitRefreshReauthorization(ctx, db, enabled, now, r, hooks) }
	assert := func(want int) {
		t.Helper()
		for _, q := range []string{"SELECT count(*) FROM fixture_lineage WHERE id='old' AND revoked=1", "SELECT count(*) FROM fixture_lineage WHERE id='new'", "SELECT count(*) FROM fixture_credential"} {
			var n int
			if err := db.QueryRow(q).Scan(&n); err != nil || n != want {
				t.Fatalf("non-atomic state: got %d want %d; %v", n, want, err)
			}
		}
	}
	if !errors.Is(commit(false), ErrOwnerReauthorization) || !errors.Is(commit(true), ErrOwnerReauthorization) {
		t.Fatal("unverified owner proof accepted")
	}
	assert(0)
	if _, err := db.Exec("UPDATE fixture_proof SET confirmed=1"); err != nil {
		t.Fatal(err)
	}
	failStore = true
	if !errors.Is(commit(true), ErrReauthorizationTransaction) {
		t.Fatal("write failure did not fail transaction")
	}
	assert(0)
	failStore = false
	if err := commit(true); err != nil {
		t.Fatal(err)
	}
	assert(1)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if !errors.Is(commit(true), ErrOwnerReauthorization) {
		t.Fatal("reauthorization replay accepted")
	}
	assert(1)
}
