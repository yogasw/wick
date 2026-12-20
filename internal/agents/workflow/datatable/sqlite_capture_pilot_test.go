package datatable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/yogasw/wick/pkg/sqlitedelta"
	"gorm.io/gorm"
)

func TestSQLiteUpdateCapturePilot(t *testing.T) {
	ctx := context.Background()
	plain := sqliteService(t)
	raw, err := plain.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	sc := Schema{Slug: "metrics", Mode: ModeStrict, UserID: "reviewed-owner", Access: Access{RowFilter: "none"}, Columns: []Column{
		{ID: "c1", Name: "score", Type: "int"}, {ID: "c2", Name: "private_name", Type: "string"},
	}}
	if err := plain.CreateTable(sc); err != nil {
		t.Fatal(err)
	}
	if err := plain.Insert(sc.Slug, map[string]any{"score": int64(7), "private_name": "secret"}); err != nil {
		t.Fatal(err)
	}
	var schema, access string
	if err := raw.QueryRow("SELECT schema_json,access_json FROM wick_data_tables WHERE slug=?", sc.Slug).Scan(&schema, &access); err != nil {
		t.Fatal(err)
	}
	sum, acl := sha256.Sum256([]byte(schema)), sha256.Sum256([]byte(access))
	scope := sqlitedelta.Scope{Stream: "pilot", Workspace: "workspace", Source: "kilo-example", Receiver: "restore-example", Slug: sc.Slug, Owner: sc.UserID,
		SchemaDigest: hex.EncodeToString(sum[:]), BaselineDigest: strings.Repeat("a", 64), BaselineGeneration: 1, KeyEpoch: 1,
		Columns: []sqlitedelta.Column{{ID: "c1", Kind: "int"}}}
	revoked := errors.New("capture review revoked")
	revoke := false
	checks := 0
	auth := func(_ context.Context, s sqlitedelta.Scope, ids []int64) error {
		if s.Receiver != scope.Receiver || len(ids) != 1 || ids[0] != 1 {
			return sqlitedelta.ErrScope
		}
		checks++
		if revoke && checks%2 == 0 {
			return revoked
		}
		return nil
	}
	pilot, err := newSQLiteUpdateCapturePilot(plain.db, scope, hex.EncodeToString(acl[:]), auth)
	if err != nil {
		t.Fatal(err)
	}
	write := func(v int64) (bool, error) { return pilot.Update(sc.Slug, map[string]any{"id": int64(1), "score": v}) }
	if found, err := write(8); found || err == nil {
		t.Fatalf("unenrolled pilot allowed write: %v %v", found, err)
	}
	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = sqlitedelta.Install(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err = sqlitedelta.Register(ctx, tx, scope); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	checks = 0
	if found, err := write(9); !found || err != nil {
		t.Fatalf("pilot update: %v %v", found, err)
	}
	b, err := sqlitedelta.Next(ctx, raw, scope)
	if err != nil || b == nil || b.Sequence != 1 || string(b.Payload) != `[{"row_id":1,"values":{"c1":9}}]` {
		t.Fatalf("unexpected scoped event: %+v %v", b, err)
	}
	checks = 0
	revoke = true
	if found, err := write(10); found || !errors.Is(err, revoked) {
		t.Fatalf("expected rollback on late revocation: %v %v", found, err)
	}
	revoke = false
	var value int64
	if err := raw.QueryRow(`SELECT json_extract(data,'$.c1') FROM wick_data_table_rows WHERE table_slug='metrics' AND id=1`).Scan(&value); err != nil || value != 9 {
		t.Fatalf("source value after rollback: %d %v", value, err)
	}
	if found, err := pilot.Update(sc.Slug, map[string]any{"id": int64(1), "private_name": "changed"}); !found || err != nil {
		t.Fatalf("excluded edit: %v %v", found, err)
	}
	var batches int
	if err := raw.QueryRow("SELECT COUNT(*) FROM wick_cp_sqlitedelta_batch").Scan(&batches); err != nil || batches != 1 {
		t.Fatalf("unexpected outbox growth: %d %v", batches, err)
	}
	var cached string
	if err := raw.QueryRow(`SELECT json_extract(data,'$.c2') FROM wick_data_table_rows WHERE table_slug='metrics' AND id=1`).Scan(&cached); err != nil || cached != "changed" {
		t.Fatalf("excluded field not committed: %s %v", cached, err)
	}
	if _, err := raw.Exec(`UPDATE wick_data_tables SET access_json='{"row_filter":"by_creator"}' WHERE slug='metrics'`); err != nil {
		t.Fatal(err)
	}
	if found, err := write(11); found || !errors.Is(err, errSQLitePilotUnavailable) {
		t.Fatalf("access policy drift: %v %v", found, err)
	}
	for label, fn := range map[string]func() error{
		"create":      func() error { return pilot.CreateTable(sc) },
		"drop":        func() error { return pilot.DropTable(sc.Slug) },
		"save":        func() error { return pilot.SaveSchema(sc) },
		"rename":      func() error { return pilot.RenameColumn(sc.Slug, "score", "renamed") },
		"drop-column": func() error { return pilot.DropColumn(sc.Slug, "score") },
		"insert":      func() error { return pilot.Insert(sc.Slug, map[string]any{"score": int64(12)}) },
		"upsert": func() error {
			_, err := pilot.Upsert(sc.Slug, map[string]any{"id": int64(1), "score": int64(12)})
			return err
		},
		"delete": func() error { _, err := pilot.Delete(sc.Slug, map[string]any{"id": int64(1)}); return err },
	} {
		if err := fn(); !errors.Is(err, errSQLitePilotUnavailable) {
			t.Fatalf("%s unexpectedly permitted: %v", label, err)
		}
	}
	other := listingsSchema()
	if err := pilot.CreateTable(other); err != nil {
		t.Fatal(err)
	}
	if err := pilot.Insert(other.Slug, map[string]any{"harga_juta": "100"}); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteUpdateCapturePilotRejectsFileDB(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "not-isolated-memory.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	_, err = newSQLiteUpdateCapturePilot(db, sqlitedelta.Scope{Slug: "metrics"}, strings.Repeat("a", 64),
		func(context.Context, sqlitedelta.Scope, []int64) error { return nil })
	if !errors.Is(err, errSQLitePilotUnavailable) {
		t.Fatalf("file database accepted: %v", err)
	}
}
