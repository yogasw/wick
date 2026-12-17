package pqstore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestInterruptedMigrationResumes(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	if err := db.Exec("CREATE TABLE examples (id TEXT PRIMARY KEY, token TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	for i := range 65 {
		id := fmt.Sprintf("%02d", i)
		if err := db.Exec("INSERT INTO examples VALUES (?, ?)", id, "wick_cenc_"+id).Error; err != nil {
			t.Fatal(err)
		}
	}
	col := Column{Table: "examples", Name: "token"}
	upgrade := func(v, _ string) (string, error) {
		return strings.Replace(v, "wick_cenc_", "wick_enc_", 1), nil
	}
	if err := db.Exec("CREATE TRIGGER stop BEFORE UPDATE ON examples WHEN old.id='35' BEGIN SELECT RAISE(ABORT, 'interrupted'); END").Error; err != nil {
		t.Fatal(err)
	}
	if n, err := Rewrite(db, col, upgrade); err == nil || n != 32 {
		t.Fatal("expected one committed page", n, err)
	}
	if err := db.Exec("DROP TRIGGER stop").Error; err != nil {
		t.Fatal(err)
	}
	if n, err := Rewrite(db, col, upgrade); err != nil || n != 33 {
		t.Fatal("resume lost data", n, err)
	}
	if n, err := Rewrite(db, col, upgrade); err != nil || n != 0 {
		t.Fatal("repeat was not idempotent", n, err)
	}
	if err := apply(db, col, []change{{record: record{ID: "01", Value: "stale"}, next: "overwrite"}}); err == nil {
		t.Fatal("concurrent update not detected")
	}
}
