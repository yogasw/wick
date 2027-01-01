package sqlitedelta

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func transact(t *testing.T, db *sql.DB, f func(*sql.Tx) error) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func TestSQLiteDeltaOutbox(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "source.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	scope := Scope{Stream: "stream", Workspace: "workspace", Source: "source", Receiver: "receiver", Slug: "table", Owner: "owner", SchemaDigest: strings.Repeat("a", 64), BaselineDigest: strings.Repeat("b", 64), BaselineGeneration: 3, KeyEpoch: 7, Columns: []Column{{ID: "c2", Kind: "int"}, {ID: "c1", Kind: "bool"}}}
	one := []Change{{RowID: 1, Values: map[string]int64{"c1": 1, "c2": 7}}}
	two := []Change{{RowID: 1, Deleted: true}}
	if err := transact(t, db, func(tx *sql.Tx) error {
		if err := Install(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec("CREATE TABLE source_rows(id INTEGER PRIMARY KEY, private_value TEXT NOT NULL)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Next(ctx, db, scope); !errors.Is(err, ErrScope) {
		t.Fatalf("unregistered: %v", err)
	}
	if err := transact(t, db, func(tx *sql.Tx) error { return Register(ctx, tx, scope) }); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("simulated source rollback")
	if err := transact(t, db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO source_rows VALUES(1,'private')"); err != nil {
			return err
		}
		if err := Append(ctx, tx, scope, one); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("rollback: %v", err)
	}
	if b, err := Next(ctx, db, scope); b != nil || err != nil {
		t.Fatalf("rolled-back event escaped: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM source_rows").Scan(&n); err != nil || n != 0 {
		t.Fatalf("source rollback: %d %v", n, err)
	}
	if err := transact(t, db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO source_rows VALUES(1,'private')"); err != nil {
			return err
		}
		return Append(ctx, tx, scope, one)
	}); err != nil {
		t.Fatal(err)
	}
	if err := transact(t, db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM source_rows WHERE id=1"); err != nil {
			return err
		}
		return Append(ctx, tx, scope, two)
	}); err != nil {
		t.Fatal(err)
	}
	first, err := Next(ctx, db, scope)
	if err != nil || first == nil || first.Sequence != 1 || bytes.Contains(first.Payload, []byte("private")) {
		t.Fatalf("first batch: %+v %v", first, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Next(ctx, db, scope)
	if err != nil || again == nil || again.Sequence != first.Sequence || again.Digest != first.Digest || !bytes.Equal(again.Payload, first.Payload) {
		t.Fatalf("retry: %+v %v", again, err)
	}
	ack := receiptFor(scope, 1, first.Digest)
	bad := receiptFor(scope, 2, first.Digest)
	if err := transact(t, db, func(tx *sql.Tx) error { return Acknowledge(ctx, tx, scope, bad) }); !errors.Is(err, ErrCursor) {
		t.Fatalf("future receipt: %v", err)
	}
	for range 2 {
		if err := transact(t, db, func(tx *sql.Tx) error { return Acknowledge(ctx, tx, scope, ack) }); err != nil {
			t.Fatal(err)
		}
	}
	second, err := Next(ctx, db, scope)
	if err != nil || second == nil || second.Sequence != 2 || string(second.Payload) != "[{\"row_id\":1,\"deleted\":true}]" {
		t.Fatalf("tombstone: %+v %v", second, err)
	}
	ack2 := receiptFor(scope, 2, second.Digest)
	if err := transact(t, db, func(tx *sql.Tx) error { return Acknowledge(ctx, tx, scope, ack2) }); err != nil {
		t.Fatal(err)
	}
	if err := transact(t, db, func(tx *sql.Tx) error { return Acknowledge(ctx, tx, scope, ack) }); !errors.Is(err, ErrCursor) {
		t.Fatalf("stale receipt: %v", err)
	}
	if b, err := Next(ctx, db, scope); b != nil || err != nil {
		t.Fatalf("empty queue needs no snapshot: %+v %v", b, err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM wick_cp_sqlitedelta_batch").Scan(&n); err != nil || n != 0 {
		t.Fatalf("prune: %d %v", n, err)
	}
	wrong := scope
	wrong.Receiver = "other"
	if _, err := Next(ctx, db, wrong); !errors.Is(err, ErrScope) {
		t.Fatalf("scope: %v", err)
	}
	for _, mutate := range []func(*Scope){
		func(s *Scope) { s.BaselineDigest = strings.Repeat("c", 64) },
		func(s *Scope) { s.BaselineGeneration++ },
		func(s *Scope) { s.KeyEpoch++ },
	} {
		altered := scope
		mutate(&altered)
		if err := transact(t, db, func(tx *sql.Tx) error { return Register(ctx, tx, altered) }); !errors.Is(err, ErrScope) {
			t.Fatalf("baseline or epoch replace: %v", err)
		}
		a, _ := scopeBytes(scope)
		b, _ := scopeBytes(altered)
		if hashPayload(a, []byte("fixed payload")) == hashPayload(b, []byte("fixed payload")) {
			t.Fatal("baseline or epoch not bound to digest")
		}
	}
	if _, err := db.Exec("UPDATE wick_cp_sqlitedelta_stream SET baseline=? WHERE id=?", strings.Repeat("c", 64), scope.Stream); err != nil {
		t.Fatal(err)
	}
	if _, err := Next(ctx, db, scope); !errors.Is(err, ErrScope) {
		t.Fatalf("stored baseline tamper: %v", err)
	}
	if _, err := db.Exec("UPDATE wick_cp_sqlitedelta_stream SET baseline=? WHERE id=?", scope.BaselineDigest, scope.Stream); err != nil {
		t.Fatal(err)
	}
	private := []Change{{RowID: 1, Values: map[string]int64{"c1": 1, "c2": 7, "c3": 1337}}}
	if err := transact(t, db, func(tx *sql.Tx) error { return Append(ctx, tx, scope, private) }); !errors.Is(err, ErrBatch) {
		t.Fatalf("unreviewed column: %v", err)
	}
}

func TestNativeRunnerKeepsPendingUntilVerified(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "runner.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := Scope{Stream: "runner", Workspace: "workspace", Source: "source", Receiver: "receiver", Slug: "table", Owner: "owner", SchemaDigest: strings.Repeat("a", 64), BaselineDigest: strings.Repeat("b", 64), BaselineGeneration: 3, KeyEpoch: 7, Columns: []Column{{ID: "c1", Kind: "int"}}}
	if err = transact(t, db, func(tx *sql.Tx) error {
		if err := Install(ctx, tx); err != nil {
			return err
		}
		if err := Register(ctx, tx, s); err != nil {
			return err
		}
		return Append(ctx, tx, s, []Change{{RowID: 1, Values: map[string]int64{"c1": 9}}})
	}); err != nil {
		t.Fatal(err)
	}
	denied := errors.New("not authorized")
	transient := errors.New("receiver unavailable")
	counter := 0
	auth := func(context.Context, Scope) error { return nil }
	deny := func(context.Context, Scope) error { return denied }
	unavailable := func(context.Context, Scope, Batch) (Receipt, error) { counter++; return Receipt{}, transient }
	if done, err := RunNext(ctx, db, s, deny, unavailable); done || !errors.Is(err, denied) || counter != 0 {
		t.Fatalf("denied: %t %v", done, err)
	}
	if done, err := RunNext(ctx, db, s, auth, unavailable); done || !errors.Is(err, transient) || counter != 1 {
		t.Fatalf("retry: %t %v", done, err)
	}
	wrong := func(_ context.Context, s Scope, b Batch) (Receipt, error) {
		counter++
		return receiptFor(s, b.Sequence, strings.Repeat("c", 64)), nil
	}
	if done, err := RunNext(ctx, db, s, auth, wrong); done || !errors.Is(err, ErrCursor) || counter != 2 {
		t.Fatalf("receipt: %t %v", done, err)
	}
	for _, mutate := range []func(*Receipt){
		func(r *Receipt) { r.BaselineDigest = strings.Repeat("c", 64) },
		func(r *Receipt) { r.BaselineGeneration++ },
		func(r *Receipt) { r.KeyEpoch++ },
	} {
		bad := func(_ context.Context, s Scope, b Batch) (Receipt, error) {
			r := receiptFor(s, b.Sequence, b.Digest)
			mutate(&r)
			return r, nil
		}
		if done, err := RunNext(ctx, db, s, auth, bad); done || !errors.Is(err, ErrCursor) {
			t.Fatalf("baseline receipt: %t %v", done, err)
		}
	}
	// Synthetic trusted publisher stub; no R2 or network dependency.
	right := func(_ context.Context, s Scope, b Batch) (Receipt, error) {
		counter++
		return receiptFor(s, b.Sequence, b.Digest), nil
	}
	if done, err := RunNext(ctx, db, s, auth, right); !done || err != nil || counter != 3 {
		t.Fatalf("verified: %t %v", done, err)
	}
	if done, err := RunNext(ctx, db, s, auth, right); done || err != nil || counter != 3 {
		t.Fatalf("empty: %t %v", done, err)
	}
}

func receiptFor(s Scope, seq int64, digest string) Receipt {
	return Receipt{Sequence: seq, Digest: digest, BaselineDigest: s.BaselineDigest, BaselineGeneration: s.BaselineGeneration, KeyEpoch: s.KeyEpoch}
}
