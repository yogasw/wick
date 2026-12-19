package syncplan

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	_ "github.com/glebarez/go-sqlite"
)

// Preview reports metadata from one SQLite read transaction. It never reads a
// credential value, creates a snapshot, or contacts a remote service.
func Preview(ctx context.Context, path string, selection Selection, countRows bool) (Plan, error) {
	if path == "" {
		return Plan{}, fmt.Errorf("SQLite file is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Plan{}, fmt.Errorf("resolve SQLite file: %w", err)
	}
	file := filepath.ToSlash(abs)
	if !strings.HasPrefix(file, "/") {
		file = "/" + file
	}
	uri := url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro&_pragma=query_only%281%29"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return Plan{}, fmt.Errorf("open SQLite: %w", err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Plan{}, fmt.Errorf("begin SQLite preview: %w", err)
	}
	defer tx.Rollback()

	names, err := listTables(ctx, tx)
	if err != nil {
		return Plan{}, err
	}
	plan, err := resolve(names, selection)
	if err != nil {
		return Plan{}, err
	}
	if countRows {
		if err := countSelected(ctx, tx, plan.Tables); err != nil {
			return Plan{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Plan{}, fmt.Errorf("finish SQLite preview: %w", err)
	}
	return plan, nil
}

func listTables(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT name FROM pragma_table_list
		WHERE "schema" = 'main' AND "type" IN ('table', 'virtual')
		  AND substr(name, 1, 7) <> 'sqlite_'
		ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list SQLite tables: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan SQLite table: %w", err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func countSelected(ctx context.Context, tx *sql.Tx, tables []Table) error {
	for i := range tables {
		if !tables[i].Selected {
			continue
		}
		identifier := "\"" + strings.ReplaceAll(tables[i].Name, "\"", "\"\"") + "\""
		var count int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM main."+identifier).Scan(&count); err != nil {
			return fmt.Errorf("count SQLite table %q: %w", tables[i].Name, err)
		}
		tables[i].Rows = &count
	}
	return nil
}
