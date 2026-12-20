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

func TestSQLiteDataTableSourceWriter(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source-writer.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	schema := `{"mode":"strict","access":{"row_filter":"none"},"columns":[{"id":"c1","type":"bool"},{"id":"c2","type":"int"},{"id":"c3","type":"string"},{"name":"id","type":"int","system":true}]}`
	d := sha256.Sum256([]byte(schema))
	s := Scope{Stream: "source-test", Workspace: "workspace", Source: "source", Receiver: "receiver", Slug: "metrics", Owner: "owner", SchemaDigest: hex.EncodeToString(d[:]), BaselineDigest: strings.Repeat("1", 64), BaselineGeneration: 3, KeyEpoch: 4, Columns: []Column{{ID: "c1", Kind: "bool"}, {ID: "c2", Kind: "int"}}}
	_, err = db.Exec(`CREATE TABLE wick_data_tables(slug TEXT PRIMARY KEY,created_by TEXT,mode TEXT,schema_json TEXT);
 CREATE TABLE wick_data_table_rows(table_slug TEXT,id INTEGER,data TEXT,PRIMARY KEY(table_slug,id));
 INSERT INTO wick_data_tables VALUES('metrics','owner','strict',?),('other','owner-else','strict',?);`, schema, schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := transact(t, db, func(tx *sql.Tx) error {
		if err := Install(ctx, tx); err != nil {
			return err
		}
		return Register(ctx, tx, s)
	}); err != nil {
		t.Fatal(err)
	}
	auth := func(_ context.Context, scope Scope, ids []int64) error {
		if scope.Slug != s.Slug || scope.Receiver != s.Receiver || len(ids) != 1 || ids[0] != 1 {
			return ErrScope
		}
		return nil
	}
	mutate := func(q string, args ...any) func(context.Context, DataTableMutationTx) error {
		return func(ctx context.Context, tx DataTableMutationTx) error {
			_, err := tx.ExecContext(ctx, q, args...)
			return err
		}
	}
	run := func(auth DataTableWriteAuthorizer, write func(context.Context, DataTableMutationTx) error) error {
		return CaptureDataTableTransaction(ctx, db, s, []int64{1}, auth, write)
	}
	expectBatch := func(seq int64, payload string) {
		t.Helper()
		b, err := Next(ctx, db, s)
		if err != nil || b == nil || b.Sequence != seq || string(b.Payload) != payload {
			t.Fatalf("unexpected batch %d: %+v %v", seq, b, err)
		}
		if err := transact(t, db, func(tx *sql.Tx) error {
			return Acknowledge(ctx, tx, s, receiptFor(s, b.Sequence, b.Digest))
		}); err != nil {
			t.Fatal(err)
		}
	}
	empty := func() {
		t.Helper()
		b, err := Next(ctx, db, s)
		if b != nil || err != nil {
			t.Fatalf("not empty: %+v %v", b, err)
		}
	}
	insert := mutate("INSERT INTO wick_data_table_rows VALUES('metrics',1,?)", `{"c1":true,"c2":7,"c3":"excluded-secret"}`)
	if err := run(auth, insert); err != nil {
		t.Fatal(err)
	}
	expectBatch(1, `[{"row_id":1,"values":{"c1":1,"c2":7}}]`)
	excluded := mutate("UPDATE wick_data_table_rows SET data=json_set(data,'$.c3','replacement') WHERE table_slug='metrics' AND id=1")
	if err := run(auth, excluded); err != nil {
		t.Fatal(err)
	}
	empty()
	edit := mutate("UPDATE wick_data_table_rows SET data=json_set(data,'$.c2',8) WHERE table_slug='metrics' AND id=1")
	if err := run(auth, edit); err != nil {
		t.Fatal(err)
	}
	expectBatch(2, `[{"row_id":1,"values":{"c1":1,"c2":8}}]`)
	var calls int
	revoked := errors.New("source policy revoked")
	authRace := func(_ context.Context, _ Scope, _ []int64) error {
		calls++
		if calls == 2 {
			return revoked
		}
		return nil
	}
	del := mutate("DELETE FROM wick_data_table_rows WHERE table_slug='metrics' AND id=1")
	if err := run(authRace, del); !errors.Is(err, revoked) {
		t.Fatalf("revocation: %v", err)
	}
	bad := mutate("UPDATE wick_data_table_rows SET data=? WHERE table_slug='metrics' AND id=1", `{"c1":true,"c2":1,"c2":2}`)
	if err := run(auth, bad); !errors.Is(err, ErrSourceShape) {
		t.Fatalf("invalid row shape: %v", err)
	}
	changedOwner := mutate("UPDATE wick_data_tables SET created_by='other-owner' WHERE slug='metrics'")
	if err := run(auth, changedOwner); !errors.Is(err, ErrSourceShape) {
		t.Fatalf("metadata mismatch: %v", err)
	}
	writerFailure := errors.New("source writer aborted")
	if err := run(auth, func(ctx context.Context, tx DataTableMutationTx) error {
		if err := del(ctx, tx); err != nil {
			return err
		}
		return writerFailure
	}); !errors.Is(err, writerFailure) {
		t.Fatalf("source callback rollback: %v", err)
	}
	empty()
	var data, owner string
	if err := db.QueryRow(`SELECT r.data,t.created_by FROM wick_data_table_rows r JOIN wick_data_tables t ON r.table_slug=t.slug
 WHERE r.table_slug='metrics' AND r.id=1`).Scan(&data, &owner); err != nil || owner != "owner" || data != `{"c1":true,"c2":8,"c3":"replacement"}` {
		t.Fatalf("source was changed after rollback: %s %s %v", data, owner, err)
	}
	if err := run(auth, del); err != nil {
		t.Fatal(err)
	}
	expectBatch(3, `[{"row_id":1,"deleted":true}]`)
	empty()
}
