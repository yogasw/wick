package datatable

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/yogasw/wick/internal/entity"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type localCaptureFixture struct {
	err             error
	failAfterAppend bool
}

func (f *localCaptureFixture) Selected(_ context.Context, _ SQLiteCaptureTx, slug string) (bool, error) {
	return slug == "metrics", f.err
}

func (f *localCaptureFixture) Before(ctx context.Context, tx SQLiteCaptureTx, slug string, ids []int64) (func() error, error) {
	image := func(id int64) (sql.NullInt64, error) {
		var v sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT json_extract(data,'$.c1') FROM wick_data_table_rows WHERE table_slug=? AND id=?", slug, id).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return sql.NullInt64{}, nil
		}
		return v, err
	}
	before := make(map[int64]sql.NullInt64)
	for _, id := range ids {
		v, err := image(id)
		if err != nil {
			return nil, err
		}
		before[id] = v
	}
	return func() error {
		for _, id := range ids {
			v, err := image(id)
			if err != nil {
				return err
			}
			if before[id] == v {
				continue
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO capture_test_outbox(row_id, value) VALUES(?,?)", id, v); err != nil {
				return err
			}
		}
		if f.failAfterAppend {
			return errCaptureUnavailable
		}
		return nil
	}, nil
}

func TestSQLiteCoreCaptureOptIn(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "core.sqlite")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := db.AutoMigrate(&entity.DataTable{}, &entity.DataTableRow{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE capture_test_outbox(seq INTEGER PRIMARY KEY,row_id INTEGER,value INTEGER)").Error; err != nil {
		t.Fatal(err)
	}
	s := NewPg(db)
	sc := Schema{Slug: "metrics", Mode: "strict", Columns: []Column{{ID: "c1", Name: "metric", Type: "int"}, {ID: "c2", Name: "label", Type: "string"}}}
	if err := s.CreateTable(sc); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.Insert("metrics", map[string]any{"metric": 7, "label": "secret"}); err != nil {
			t.Fatal(err)
		}
	}
	other := sc
	other.Slug = "other"
	if err := s.CreateTable(other); err != nil {
		t.Fatal(err)
	}
	f := &localCaptureFixture{}
	c, err := newPgWithSQLiteCapture(db, f)
	if err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		var n int
		if err := db.Raw("SELECT count(*) FROM capture_test_outbox").Scan(&n).Error; err != nil || n != want {
			t.Fatalf("outbox %d want %d: %v", n, want, err)
		}
	}
	update := func(id, val int) (bool, error) { return c.Update("metrics", map[string]any{"id": id, "metric": val}) }
	if ok, err := update(1, 8); err != nil || !ok {
		t.Fatalf("update: %v %v", ok, err)
	}
	count(1)
	if ok, err := update(1, 8); err != nil || !ok {
		t.Fatalf("no-op: %v %v", ok, err)
	}
	if ok, err := update(99, 8); err != nil || ok {
		t.Fatalf("missing: %v %v", ok, err)
	}
	if ok, err := c.Update("metrics", map[string]any{"id": 1, "label": "updated"}); err != nil || !ok {
		t.Fatalf("excluded: %v %v", ok, err)
	}
	count(1)
	f.failAfterAppend = true
	if ok, err := update(1, 9); err == nil || ok {
		t.Fatalf("rollback: %v %v", ok, err)
	}
	count(1)
	var v int
	if err := db.Raw("SELECT json_extract(data,'$.c1') FROM wick_data_table_rows WHERE table_slug='metrics' AND id=1").Scan(&v).Error; err != nil || v != 8 {
		t.Fatalf("source rollback: %d %v", v, err)
	}
	if n, err := c.Delete("metrics", map[string]any{"id": 1}); err == nil || n != 0 {
		t.Fatalf("delete rollback: %d %v", n, err)
	}
	count(1)
	f.failAfterAppend = false
	if n, err := c.Delete("metrics", map[string]any{}); err != nil || n != 2 {
		t.Fatalf("delete: %d %v", n, err)
	}
	count(3)
	var tombstones int
	if err := db.Raw("SELECT count(*) FROM capture_test_outbox WHERE value IS NULL").Scan(&tombstones).Error; err != nil || tombstones != 2 {
		t.Fatalf("tombstones: %d %v", tombstones, err)
	}
	if n, err := c.Delete("metrics", map[string]any{}); err != nil || n != 0 {
		t.Fatalf("empty delete: %d %v", n, err)
	}
	count(3)
	for _, fn := range []func() error{
		func() error { return c.Insert("metrics", map[string]any{"metric": 1}) },
		func() error { _, err := c.Upsert("metrics", map[string]any{"metric": 1}); return err },
		func() error { return c.DropTable("metrics") },
		func() error { return c.SaveSchema(sc) },
		func() error { return c.RenameColumn("metrics", "metric", "renamed") },
		func() error { return c.DropColumn("metrics", "metric") },
	} {
		if err := fn(); !errors.Is(err, errCaptureUnsupported) {
			t.Fatalf("unguarded mutation: %v", err)
		}
	}
	if err := c.Insert("other", map[string]any{"metric": 1}); err != nil {
		t.Fatalf("unselected: %v", err)
	}
	count(3)
	f.err = errors.New("policy unavailable")
	if err := c.Insert("other", map[string]any{"metric": 1}); !errors.Is(err, f.err) {
		t.Fatalf("fail closed: %v", err)
	}
}

func TestSQLiteCoreCaptureOversizedDeleteAndMemoryRejected(t *testing.T) {
	memory := sqliteService(t)
	if _, err := newPgWithSQLiteCapture(memory.db, &localCaptureFixture{}); !errors.Is(err, errCaptureUnavailable) {
		t.Fatalf("in-memory source admitted: %v", err)
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "oversized.sqlite")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := db.AutoMigrate(&entity.DataTable{}, &entity.DataTableRow{}); err != nil {
		t.Fatal(err)
	}
	s := NewPg(db)
	if err := s.CreateTable(Schema{Slug: "metrics", Mode: "strict", Columns: []Column{{ID: "c1", Name: "metric", Type: "int"}}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxCaptureRows+1; i++ {
		if err := s.Insert("metrics", map[string]any{"metric": i}); err != nil {
			t.Fatal(err)
		}
	}
	c, err := newPgWithSQLiteCapture(db, &localCaptureFixture{})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := c.Delete("metrics", map[string]any{}); n != 0 || !errors.Is(err, errCaptureUnsupported) {
		t.Fatalf("bounded delete: %d %v", n, err)
	}
	if n, err := c.Count("metrics", map[string]any{}); err != nil || n != maxCaptureRows+1 {
		t.Fatalf("source rows changed: %d %v", n, err)
	}
}
