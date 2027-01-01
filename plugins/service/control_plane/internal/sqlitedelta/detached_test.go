package sqlitedelta

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func detachedTestScope() Scope {
	return Scope{Stream: "delta", Workspace: "demo", Source: "source-node", Receiver: "restore-node", Slug: "metrics", Owner: "owner",
		SchemaDigest: strings.Repeat("a", 64), BaselineDigest: strings.Repeat("b", 64), BaselineGeneration: 4, KeyEpoch: 3,
		Columns: []Column{{ID: "c1", Kind: "int"}}}
}

func detachedTestDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestDetachedReplayEndToEnd(t *testing.T) {
	ctx := context.Background()
	scope := detachedTestScope()
	source := detachedTestDB(t, "source.sqlite")
	target := detachedTestDB(t, "target.sqlite")
	seed := []Change{{RowID: 1, Values: map[string]int64{"c1": 7}}}
	verifySeed := func(_ context.Context, s Scope, projection []byte) error {
		if s.Receiver != scope.Receiver || s.KeyEpoch != scope.KeyEpoch || string(projection) != `[{"row_id":1,"values":{"c1":7}}]` {
			return ErrScope
		}
		return nil
	}
	if err := RegisterDetachedBaseline(ctx, target, scope, seed, verifySeed); err != nil {
		t.Fatal(err)
	}
	if err := transact(t, source, func(tx *sql.Tx) error {
		if err := Install(ctx, tx); err != nil {
			return err
		}
		return Register(ctx, tx, scope)
	}); err != nil {
		t.Fatal(err)
	}
	for _, d := range [][]Change{
		{{RowID: 1, Values: map[string]int64{"c1": 8}}, {RowID: 2, Values: map[string]int64{"c1": 9}}},
		{{RowID: 1, Deleted: true}},
	} {
		if err := transact(t, source, func(tx *sql.Tx) error { return Append(ctx, tx, scope, d) }); err != nil {
			t.Fatal(err)
		}
	}
	lost := errors.New("lost durable receiver acknowledgement")
	attempts := 0
	var first Batch
	// Synthetic trust stub verifies the intended route only. Production
	// must independently verify the real authenticated scope and envelope.
	verify := func(_ context.Context, s Scope, b Batch) error {
		if s.Receiver != scope.Receiver || s.BaselineDigest != scope.BaselineDigest || s.KeyEpoch != scope.KeyEpoch || b.Sequence < 1 {
			return ErrScope
		}
		return nil
	}
	publish := func(ctx context.Context, s Scope, b Batch) (Receipt, error) {
		attempts++
		if attempts == 1 {
			first = b
			first.Payload = append([]byte(nil), b.Payload...)
		}
		r, err := ApplyDetached(ctx, target, s, b, verify)
		if err == nil && attempts == 1 {
			return Receipt{}, lost
		}
		return r, err
	}
	auth := func(context.Context, Scope) error { return nil }
	if done, err := RunNext(ctx, source, scope, auth, publish); done || !errors.Is(err, lost) {
		t.Fatalf("lost acknowledgement: %t %v", done, err)
	}
	var resumedCursor int64
	if err := target.QueryRow("SELECT seq FROM wick_cp_sqlitedelta_restore_stream WHERE id=?", scope.Stream).Scan(&resumedCursor); err != nil || resumedCursor != 1 {
		t.Fatalf("receiver committed before lost network receipt: %d %v", resumedCursor, err)
	}
	for range 2 {
		if done, err := RunNext(ctx, source, scope, auth, publish); !done || err != nil {
			t.Fatalf("replay: %t %v", done, err)
		}
	}
	if done, err := RunNext(ctx, source, scope, auth, publish); done || err != nil || attempts != 3 {
		t.Fatalf("empty queue published: %t %v %d", done, err, attempts)
	}
	if _, err := ApplyDetached(ctx, target, scope, first, verify); !errors.Is(err, ErrCursor) {
		t.Fatalf("stale replay: %v", err)
	}
	if err := RegisterDetachedBaseline(ctx, target, scope, seed, verifySeed); err != nil {
		t.Fatalf("exact seed retry: %v", err)
	}
	var n int
	if err := target.QueryRow("SELECT COUNT(*) FROM wick_cp_sqlitedelta_restore_row WHERE stream=?", scope.Stream).Scan(&n); err != nil || n != 1 {
		t.Fatalf("detached row count after deletion: %d %v", n, err)
	}
	var row int64
	var values []byte
	if err := target.QueryRow("SELECT row_id,values_json FROM wick_cp_sqlitedelta_restore_row WHERE stream=?", scope.Stream).Scan(&row, &values); err != nil || row != 2 || string(values) != `{"c1":9}` {
		t.Fatalf("wrong surviving row: %d %q %v", row, values, err)
	}
}

func TestDetachedReplayRejectsWrongBindingAndRollsBack(t *testing.T) {
	ctx := context.Background()
	target := detachedTestDB(t, "detached.sqlite")
	scope := detachedTestScope()
	ver := func(context.Context, Scope, Batch) error { return nil }
	if err := RegisterDetachedBaseline(ctx, target, scope, nil, func(context.Context, Scope, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	canonical, err := scopeBytes(scope)
	if err != nil {
		t.Fatal(err)
	}
	build := func(seq int64, d []Change) Batch {
		t.Helper()
		p, err := batchBytes(scope, d)
		if err != nil {
			t.Fatal(err)
		}
		return Batch{Sequence: seq, Digest: hashPayload(canonical, p), Payload: p}
	}
	first := build(1, []Change{{RowID: 1, Values: map[string]int64{"c1": 7}}})
	gap := first
	gap.Sequence = 3
	if _, err := ApplyDetached(ctx, target, scope, gap, ver); !errors.Is(err, ErrCursor) {
		t.Fatalf("gap: %v", err)
	}
	for _, adjust := range []func(*Scope){
		func(s *Scope) { s.Receiver = "other" },
		func(s *Scope) { s.BaselineDigest = strings.Repeat("d", 64) },
		func(s *Scope) { s.BaselineGeneration++ },
		func(s *Scope) { s.SchemaDigest = strings.Repeat("e", 64) },
		func(s *Scope) { s.KeyEpoch++ },
	} {
		s := scope
		adjust(&s)
		if _, err := ApplyDetached(ctx, target, s, first, ver); !errors.Is(err, ErrBatch) {
			t.Fatalf("changed scope: %v", err)
		}
	}
	dupe := []byte(`[{"row_id":1,"values":{"c1":7,"c1":9}}]`)
	if _, err := ApplyDetached(ctx, target, scope, Batch{Sequence: 1, Payload: dupe, Digest: hashPayload(canonical, dupe)}, ver); !errors.Is(err, ErrBatch) {
		t.Fatalf("noncanonical: %v", err)
	}
	bad := build(1, []Change{{RowID: 1, Values: map[string]int64{"c1": 7}}, {RowID: 2, Deleted: true}})
	if _, err := ApplyDetached(ctx, target, scope, bad, ver); !errors.Is(err, ErrDetachedConflict) {
		t.Fatalf("missing tombstone: %v", err)
	}
	var n int
	if err := target.QueryRow("SELECT count(*) FROM wick_cp_sqlitedelta_restore_row").Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial restore leaked: %d %v", n, err)
	}
	revoked := errors.New("revoked before receiver commit")
	checks := 0
	if _, err := ApplyDetached(ctx, target, scope, first, func(context.Context, Scope, Batch) error {
		checks++
		if checks == 2 {
			return revoked
		}
		return nil
	}); !errors.Is(err, revoked) {
		t.Fatalf("late revocation: %v", err)
	}
	var after int64
	if err := target.QueryRow("SELECT seq FROM wick_cp_sqlitedelta_restore_stream WHERE id=?", scope.Stream).Scan(&after); err != nil || after != 0 {
		t.Fatalf("cursor advanced after failure: %d %v", after, err)
	}
	r, err := ApplyDetached(ctx, target, scope, first, ver)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ApplyDetached(ctx, target, scope, first, ver)
	if err != nil || again != r {
		t.Fatalf("exact receipt retry: %+v %v", again, err)
	}
	conflict := build(1, []Change{{RowID: 1, Values: map[string]int64{"c1": 8}}})
	if _, err := ApplyDetached(ctx, target, scope, conflict, ver); !errors.Is(err, ErrCursor) {
		t.Fatalf("conflicting replay: %v", err)
	}
}

func TestDetachedReplayRefusesActiveWickDB(t *testing.T) {
	ctx := context.Background()
	db := detachedTestDB(t, "active-fixture.sqlite")
	if _, err := db.Exec(`CREATE TABLE wick_data_tables(id INTEGER PRIMARY KEY);INSERT INTO wick_data_tables VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	scope := detachedTestScope()
	err := RegisterDetachedBaseline(ctx, db, scope, nil, func(context.Context, Scope, []byte) error { return nil })
	if !errors.Is(err, ErrDetachedDatabase) {
		t.Fatalf("non-detached DB allowed: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name LIKE 'wick_cp_sqlitedelta_restore_%'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("created receiver objects in active DB: %d %v", n, err)
	}
}
