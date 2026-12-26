package sqlitelifecycle

import (
	"context"
	"gorm.io/gorm"
)

// AcquireGORMMigrationIfProvisioned coordinates schema/format changes on the
// exact file SQLite actually opened, not on a guessed configuration path.
func AcquireGORMMigrationIfProvisioned(ctx context.Context, db *gorm.DB) (*Lease, error) {
	if db.Dialector.Name() != "sqlite" {
		return nil, nil
	}
	var path string
	if e := db.Raw("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path).Error; e != nil {
		return nil, e
	}
	if path == "" {
		return nil, nil
	}
	return AcquireMigrationIfProvisioned(ctx, path)
}
