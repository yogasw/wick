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
	if st, err := Rewrite(db, col, upgrade); err == nil || st.Updated != 32 {
		t.Fatal("expected one committed page", st, err)
	}
	if err := db.Exec("DROP TRIGGER stop").Error; err != nil {
		t.Fatal(err)
	}
	if st, err := Rewrite(db, col, upgrade); err != nil || st.Updated != 33 {
		t.Fatal("resume lost data", st, err)
	}
	if st, err := Rewrite(db, col, upgrade); err != nil || st.Updated != 0 {
		t.Fatal("repeat was not idempotent", st, err)
	}
	stale := []change{
		{record: record{ID: "01", Value: "stale"}, next: "overwrite"},
		{record: record{ID: "02", Value: "wick_enc_02"}, next: "fresh"},
	}
	conflicts, err := apply(db, col, stale)
	if err != nil || conflicts != 1 {
		t.Fatal("concurrent update must be skipped, not fatal", conflicts, err)
	}
	var got []string
	if err := db.Raw("SELECT token FROM examples WHERE id IN ('01','02') ORDER BY id").Scan(&got).Error; err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "wick_enc_01" || got[1] != "fresh" {
		t.Fatal("conflict overwrote a row or dropped the rest of the page", got)
	}
}
