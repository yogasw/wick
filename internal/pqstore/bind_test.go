package pqstore

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/pqwrap"
)

func TestBindRejectsReplacement(t *testing.T) {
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
	dir := t.TempDir()
	for _, name := range []string{"original", "original", "other", "original"} {
		p, err := pqwrap.Ensure(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		err = Bind(db, p)
		if (err != nil) != (name == "other") {
			t.Fatalf("bind %s: %v", name, err)
		}
	}
}
