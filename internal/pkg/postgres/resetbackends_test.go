package postgres

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestResetStaleBackendsSkipsSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	// Must be a no-op: SQLite has no pg_stat_activity and no plan cache.
	resetStaleBackends(db)
	if err := db.Exec("SELECT 1").Error; err != nil {
		t.Fatalf("db unusable after reset: %v", err)
	}
}
