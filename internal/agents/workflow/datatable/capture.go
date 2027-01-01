package datatable

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"gorm.io/gorm"
)

// SQLiteCaptureTx is the core writer's existing transaction connection.
// The trusted, local implementation may read current policy/projection and
// append its durable outbox here. It must not commit, issue transaction
// control SQL, call remote services or retain the connection after return.
type SQLiteCaptureTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// SQLiteWriteCapture is an in-process integration seam, not an activation
// API. Selected must independently resolve local durable configuration in
// the same transaction and return an error on unavailable/invalid policy.
// Before reads the exact approved preimages; the returned function reads
// approved postimages, checks current policy, and appends at most one batch.
// Errors from either stage roll back the entire core write.
type SQLiteWriteCapture interface {
	Selected(context.Context, SQLiteCaptureTx, string) (bool, error)
	Before(context.Context, SQLiteCaptureTx, string, []int64) (func() error, error)
}

var errCaptureUnsupported = errors.New("mutation is unsupported for selected SQLite capture source")
var errCaptureUnavailable = errors.New("SQLite capture transaction or policy unavailable")

const maxCaptureRows = 128

// newPgWithSQLiteCapture is intentionally local to this package until a
// durable cross-instance fence and complete source writer coverage exist.
// Existing NewPg service construction is unchanged. Never construct a second,
// uninstrumented writer for an enrolled source.
func newPgWithSQLiteCapture(db *gorm.DB, capture SQLiteWriteCapture) (*PgService, error) {
	if db == nil || db.Dialector.Name() != "sqlite" || capture == nil {
		return nil, errCaptureUnavailable
	}
	var info struct {
		File string
	}
	if err := db.Raw("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&info).Error; err != nil || info.File == "" {
		return nil, errCaptureUnavailable
	}
	return &PgService{db: db, capture: capture}, nil
}

func (s *PgService) captureSelection(tx *gorm.DB, slug string) (SQLiteCaptureTx, bool, error) {
	if s.capture == nil {
		return nil, false, nil
	}
	pool, ok := tx.Statement.ConnPool.(SQLiteCaptureTx)
	if !ok {
		return nil, false, errCaptureUnavailable
	}
	selected, err := s.capture.Selected(tx.Statement.Context, pool, slug)
	return pool, selected, err
}

func (s *PgService) guardUnsupportedCapture(tx *gorm.DB, slug string) error {
	_, selected, err := s.captureSelection(tx, slug)
	if err != nil {
		return err
	}
	if selected {
		return errCaptureUnsupported
	}
	return nil
}

func (s *PgService) withCapture(tx *gorm.DB, pool SQLiteCaptureTx, slug string, ids []int64, write func() error) error {
	if len(ids) == 0 || len(ids) > maxCaptureRows {
		return errCaptureUnsupported
	}
	for i, id := range ids {
		if id <= 0 || (i > 0 && ids[i-1] >= id) {
			return errCaptureUnsupported
		}
	}
	finish, err := s.capture.Before(tx.Statement.Context, pool, slug, slices.Clone(ids))
	if err != nil {
		return err
	}
	if finish == nil {
		return errCaptureUnavailable
	}
	if err := write(); err != nil {
		return err
	}
	return finish()
}
