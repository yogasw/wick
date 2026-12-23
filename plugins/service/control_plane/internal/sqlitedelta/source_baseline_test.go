package sqlitedelta

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisterSourceBaseline(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	schema := `{"mode":"strict","access":{"row_filter":"none"},"columns":[{"id":"c1","type":"int"},{"id":"c2","type":"string"}]}`
	digest := sha256.Sum256([]byte(schema))
	scope := Scope{Stream: "stream", Workspace: "workspace", Source: "source", Receiver: "receiver", Slug: "metrics", Owner: "owner", SchemaDigest: hex.EncodeToString(digest[:]), BaselineDigest: strings.Repeat("1", 64), BaselineGeneration: 1, KeyEpoch: 1, Columns: []Column{{ID: "c1", Kind: "int"}}}
	_, err = db.Exec(`CREATE TABLE wick_data_tables(slug TEXT PRIMARY KEY,created_by TEXT,mode TEXT,schema_json TEXT);
CREATE TABLE wick_data_table_rows(table_slug TEXT,id INTEGER,data TEXT,PRIMARY KEY(table_slug,id));
INSERT INTO wick_data_tables VALUES('metrics','owner','strict',?);
INSERT INTO wick_data_table_rows VALUES('metrics',2,'{"c1":9,"c2":"excluded"}'),('metrics',1,'{"c1":7,"c2":"secret"}'),('other',1,'{"c1":99}');`, schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := transact(t, db, func(tx *sql.Tx) error { return Install(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
	mismatch := errors.New("receipt does not match")
	verify := func(_ context.Context, got Scope, data []byte) error {
		if got.Stream != scope.Stream || got.BaselineDigest != scope.BaselineDigest || string(data) != `[{"row_id":1,"values":{"c1":7}},{"row_id":2,"values":{"c1":9}}]` {
			return mismatch
		}
		return nil
	}
	receiver := detachedTestDB(t, "receiver.sqlite")
	if err := RegisterDetachedBaseline(ctx, receiver, scope, []Change{
		{RowID: 1, Values: map[string]int64{"c1": 7}},
		{RowID: 2, Values: map[string]int64{"c1": 9}},
	}, verify); err != nil {
		t.Fatal(err)
	}
	var calls int
	if err := RegisterSourceBaseline(ctx, db, scope, func(ctx context.Context, s Scope, b []byte) error {
		calls++
		if calls == 2 {
			return mismatch
		}
		return verify(ctx, s, b)
	}); !errors.Is(err, mismatch) {
		t.Fatalf("late revocation: %v", err)
	}
	var streams int
	if err := db.QueryRow("SELECT count(*) FROM wick_cp_sqlitedelta_stream").Scan(&streams); err != nil || streams != 0 {
		t.Fatalf("rollback: %d, %v", streams, err)
	}
	if err := RegisterSourceBaseline(ctx, db, scope, func(ctx context.Context, s Scope, b []byte) error {
		if err := verify(ctx, s, b); err != nil {
			return err
		}
		// An uninstrumented writer races between projection read and
		// enrollment. With WAL it can commit, but enrollment must fail
		// rather than registering the stale snapshot.
		_, err := db.Exec("UPDATE wick_data_table_rows SET data=json_set(data,'$.c1',8) WHERE table_slug='metrics' AND id=1")
		return err
	}); err == nil {
		t.Fatal("stale concurrent snapshot was enrolled")
	}
	if err := db.QueryRow("SELECT count(*) FROM wick_cp_sqlitedelta_stream").Scan(&streams); err != nil || streams != 0 {
		t.Fatalf("stale enrollment: %d, %v", streams, err)
	}
	var value int
	if err := db.QueryRow("SELECT json_extract(data,'$.c1') FROM wick_data_table_rows WHERE table_slug='metrics' AND id=1").Scan(&value); err != nil || value != 8 {
		t.Fatalf("racing writer: %d, %v", value, err)
	}
	if _, err := db.Exec("UPDATE wick_data_table_rows SET data=json_set(data,'$.c1',7) WHERE table_slug='metrics' AND id=1"); err != nil {
		t.Fatal(err)
	}
	if err := RegisterSourceBaseline(ctx, db, scope, verify); err != nil {
		t.Fatal(err)
	}
	if err := RegisterSourceBaseline(ctx, db, scope, verify); err != nil {
		t.Fatal("exact retry:", err)
	}
	auth := func(context.Context, Scope, []int64) error { return nil }
	if err := CaptureDataTableTransaction(ctx, db, scope, []int64{1}, auth, func(ctx context.Context, tx DataTableMutationTx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM wick_data_table_rows WHERE table_slug='metrics' AND id=1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := RegisterSourceBaseline(ctx, db, scope, verify); !errors.Is(err, mismatch) {
		t.Fatalf("expected stale receipt rejection: %v", err)
	}
	batch, err := Next(ctx, db, scope)
	if err != nil || batch == nil || batch.Sequence != 1 || string(batch.Payload) != `[{"row_id":1,"deleted":true}]` {
		t.Fatalf("unexpected pending batch: %+v, %v", batch, err)
	}
	// Synthetic verifier binds the exact expected delivery; production
	// authenticates sender, envelope and signature rather than this stub.
	verifyBatch := func(_ context.Context, s Scope, b Batch) error {
		if s.Stream != scope.Stream || b.Sequence != batch.Sequence || b.Digest != batch.Digest || string(b.Payload) != string(batch.Payload) {
			return mismatch
		}
		return nil
	}
	receipt, err := ApplyDetached(ctx, receiver, scope, *batch, verifyBatch)
	if err != nil {
		t.Fatal(err)
	}
	retried, err := ApplyDetached(ctx, receiver, scope, *batch, verifyBatch)
	if err != nil || receipt != retried {
		t.Fatalf("lost receipt retry: %+v, %v", retried, err)
	}
	if err := transact(t, db, func(tx *sql.Tx) error {
		return Acknowledge(ctx, tx, scope, retried)
	}); err != nil {
		t.Fatal(err)
	}
	if next, err := Next(ctx, db, scope); err != nil || next != nil {
		t.Fatalf("acknowledged queue: %+v, %v", next, err)
	}
	if err := receiver.QueryRow("SELECT count(*) FROM wick_cp_sqlitedelta_restore_row").Scan(&streams); err != nil || streams != 1 {
		t.Fatalf("restored rows: %d, %v", streams, err)
	}
	if err := receiver.QueryRow("SELECT row_id FROM wick_cp_sqlitedelta_restore_row").Scan(&value); err != nil || value != 2 {
		t.Fatalf("replayed tombstone: %d, %v", value, err)
	}

}
