package datatable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/yogasw/wick/pkg/sqlitedelta"
	"gorm.io/gorm"
)

var errSQLitePilotUnavailable = errors.New("reviewed SQLite update capture pilot unavailable or mutation unsupported")

// SQLite capture is deliberately limited to an isolated in-memory SQLite
// service instance. Ordinary NewPg, persistent DBs, PostgreSQL, MCP and plugin
// registration cannot activate it. An older or second writer sharing the
// same database would break coverage, so this is not a readiness signal.
type sqliteUpdateCapturePilot struct {
	scope        sqlitedelta.Scope
	accessDigest string
	authorize    sqlitedelta.DataTableWriteAuthorizer
}

func newSQLiteUpdateCapturePilot(db *gorm.DB, scope sqlitedelta.Scope, accessDigest string, authorize sqlitedelta.DataTableWriteAuthorizer) (*PgService, error) {
	if !dialectOf(db).sqlite || authorize == nil || scope.Slug == "" {
		return nil, errSQLitePilotUnavailable
	}
	digest, err := hex.DecodeString(accessDigest)
	if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != accessDigest {
		return nil, errSQLitePilotUnavailable
	}
	raw, err := db.DB()
	if err != nil || raw.Stats().MaxOpenConnections != 1 {
		return nil, errSQLitePilotUnavailable
	}
	rows, err := db.Raw("PRAGMA database_list").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var i int
		var name, file string
		if err := rows.Scan(&i, &name, &file); err != nil {
			return nil, err
		}
		if name != "main" || file != "" {
			return nil, errSQLitePilotUnavailable
		}
		count++
	}
	if rows.Err() != nil || count != 1 {
		return nil, errSQLitePilotUnavailable
	}
	scope.Columns = slices.Clone(scope.Columns)
	return &PgService{db: db, sqliteCapture: &sqliteUpdateCapturePilot{scope: scope, accessDigest: accessDigest, authorize: authorize}}, nil
}

func (p *sqliteUpdateCapturePilot) matches(slug string) bool {
	return p != nil && strings.EqualFold(p.scope.Slug, slug)
}

func (s *PgService) disallowPilotMutation(slug string) error {
	if s.sqliteCapture.matches(slug) {
		return errSQLitePilotUnavailable
	}
	return nil
}

func (p *sqliteUpdateCapturePilot) capture(tx *gorm.DB, slug string, id int64, apply func() error) error {
	if slug != p.scope.Slug || tx == nil || tx.Statement == nil {
		return errSQLitePilotUnavailable
	}
	raw, ok := tx.Statement.ConnPool.(sqlitedelta.DataTableSourceTx)
	if !ok {
		return errSQLitePilotUnavailable
	}
	ctx := tx.Statement.Context
	if ctx == nil {
		return errSQLitePilotUnavailable
	}
	check := func(ctx context.Context, s sqlitedelta.Scope, rows []int64) error {
		// Wick stores the live access policy separately from schema_json.
		// Check and pin it inside the same SQL transaction as both writes.
		var access string
		err := raw.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(access_json AS BLOB))<=65536
		  THEN access_json END FROM main.wick_data_tables WHERE slug COLLATE BINARY=? AND created_by COLLATE BINARY=?`,
			s.Slug, s.Owner).Scan(&access)
		if err != nil {
			return errSQLitePilotUnavailable
		}
		sum := sha256.Sum256([]byte(access))
		if hex.EncodeToString(sum[:]) != p.accessDigest {
			return errSQLitePilotUnavailable
		}
		var acl *struct {
			RowFilter string `json:"row_filter"`
		}
		if json.Unmarshal([]byte(access), &acl) != nil || acl == nil ||
			(acl.RowFilter != "" && acl.RowFilter != "none") {
			return errSQLitePilotUnavailable
		}
		return p.authorize(ctx, s, rows)
	}
	return sqlitedelta.CaptureDataTableInTransaction(ctx, raw, p.scope, []int64{id}, check,
		func(context.Context, sqlitedelta.DataTableMutationTx) error { return apply() })
}
