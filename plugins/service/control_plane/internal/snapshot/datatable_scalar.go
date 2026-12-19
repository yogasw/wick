package snapshot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

const DataTableScalarDataset = "datatable_scalar_v1"

type DataTableScalarRequest struct {
	Scope                               Scope
	Source, Scratch                     string
	Slug, OwnerID, ExpectedSchemaDigest string
	RowIDs                              []int64
	ReviewedColumns, Include, Exclude   []string
}

// DataTableScalarAuthorizer must independently authenticate the owner and
// authorize the exact destination, table, pinned schema, row IDs and columns.
// DB CreatedBy is checked for consistency, not treated as an ACL.
type DataTableScalarAuthorizer func(context.Context, DataTableScalarRequest) error

// ExportDataTableScalars creates a partial, non-runtime SQLite image from an
// exact reviewed strict-table column/row selection. Never use this image as
// a Wick database or as an authorization to share credentials.
func ExportDataTableScalars(ctx context.Context, r DataTableScalarRequest, auth DataTableScalarAuthorizer) (image []byte, retErr error) {
	r = cloneScalarRequest(r)
	cols, err := scalarColumns(r)
	if err != nil || auth == nil {
		return nil, ErrInventoryScope
	}
	check := func() error {
		if ctx.Err() != nil || auth(ctx, cloneScalarRequest(r)) != nil {
			return ErrInventoryScope
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	input, err := sql.Open("sqlite", inventoryURI(r.Source, "mode=ro&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=temp_store(2)"))
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer input.Close()
	src, err := input.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer src.Rollback()
	kinds, err := checkScalarSchema(ctx, src, r, cols)
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp(r.Scratch, "wick-datatable-scalar-")
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			clear(image)
			image = nil
			retErr = errors.Join(retErr, ErrInventoryShape)
		}
	}()
	if verifyMemoryScratch(dir) != nil {
		return nil, ErrInventoryShape
	}
	path := filepath.Join(dir, "scalar.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil || f.Close() != nil {
		return nil, ErrInventoryShape
	}
	out, err := sql.Open("sqlite", inventoryURI(path, "mode=rw&_pragma=foreign_keys(1)&_pragma=trusted_schema(0)&_pragma=temp_store(2)"))
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer out.Close()
	out.SetMaxOpenConns(1)
	tx, err := out.BeginTx(ctx, nil)
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE sync_scalar_rows(id INTEGER PRIMARY KEY CHECK(id>0)) STRICT;
	CREATE TABLE sync_scalar_cells(row_id INTEGER NOT NULL REFERENCES sync_scalar_rows(id), column_id TEXT NOT NULL,
	 kind TEXT NOT NULL CHECK(kind IN('bool','int')), value INTEGER NOT NULL,
	 CHECK(kind='int' OR value IN(0,1)), PRIMARY KEY(row_id,column_id)) STRICT;`); err != nil {
		return nil, ErrInventoryShape
	}
	for _, id := range r.RowIDs {
		if err := copyScalarRow(ctx, src, tx, r.Slug, id, cols, kinds); err != nil {
			return nil, err
		}
	}
	if tx.Commit() != nil {
		return nil, ErrInventoryShape
	}
	schema, err := OfflineSchemaDigest(ctx, out)
	if err != nil || out.Close() != nil || verifyOfflineSQLite(ctx, path, schema) != nil {
		return nil, ErrInventoryShape
	}
	if err := check(); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxImage {
		return nil, ErrInventoryShape
	}
	image, err = os.ReadFile(path)
	if err != nil || verifyImage(image) != nil {
		clear(image)
		return nil, ErrInventoryShape
	}
	return image, nil
}

func cloneScalarRequest(r DataTableScalarRequest) DataTableScalarRequest {
	r.RowIDs = slices.Clone(r.RowIDs)
	r.ReviewedColumns = slices.Clone(r.ReviewedColumns)
	r.Include = slices.Clone(r.Include)
	r.Exclude = slices.Clone(r.Exclude)
	return r
}

func scalarColumns(r DataTableScalarRequest) ([]string, error) {
	if r.Scope.Dataset != DataTableScalarDataset || !filepath.IsAbs(r.Source) || !filepath.IsAbs(r.Scratch) ||
		!validIdentifier(r.Slug) || len(r.Slug) > 80 || !validIdentifier(r.OwnerID) || len(r.OwnerID) > 36 ||
		!offlineDigestValid(r.ExpectedSchemaDigest) || len(r.RowIDs) == 0 || len(r.RowIDs) > 128 ||
		len(r.ReviewedColumns) == 0 || len(r.ReviewedColumns) > 32 || hasInventoryDuplicates(r.ReviewedColumns) ||
		(len(r.Include) > 0) == (len(r.Exclude) > 0) {
		return nil, ErrInventoryScope
	}
	if _, err := associatedData(r.Scope); err != nil {
		return nil, ErrInventoryScope
	}
	seen := make(map[int64]bool, len(r.RowIDs))
	for _, id := range r.RowIDs {
		if id <= 0 || seen[id] {
			return nil, ErrInventoryScope
		}
		seen[id] = true
	}
	for _, id := range r.ReviewedColumns {
		if !validScalarColumnID(id) {
			return nil, ErrInventoryScope
		}
	}
	for _, filter := range [][]string{r.Include, r.Exclude} {
		if len(filter) > 32 || hasInventoryDuplicates(filter) {
			return nil, ErrInventoryScope
		}
		for _, id := range filter {
			if !slices.Contains(r.ReviewedColumns, id) {
				return nil, ErrInventoryScope
			}
		}
	}
	cols := slices.Clone(r.Include)
	if len(r.Exclude) > 0 {
		for _, id := range r.ReviewedColumns {
			if !slices.Contains(r.Exclude, id) {
				cols = append(cols, id)
			}
		}
	}
	if len(cols) == 0 {
		return nil, ErrInventoryScope
	}
	slices.Sort(cols)
	return cols, nil
}

func validScalarColumnID(id string) bool {
	if len(id) < 2 || len(id) > 10 || id[0] != 'c' || id[1] == '0' {
		return false
	}
	n, err := strconv.ParseUint(id[1:], 10, 32)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id[1:]
}

func checkScalarSchema(ctx context.Context, tx *sql.Tx, r DataTableScalarRequest, cols []string) (map[string]string, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_list WHERE "schema"='main' AND type='table'
		AND name COLLATE BINARY IN('wick_data_tables','wick_data_table_rows')`).Scan(&n); err != nil || n != 2 {
		return nil, ErrInventoryShape
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_data_tables WHERE slug COLLATE BINARY=?`, r.Slug).Scan(&n); err != nil || n != 1 {
		return nil, ErrInventoryShape
	}
	var schema string
	if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(schema_json AS BLOB)) <= 65536 THEN schema_json END
		FROM main.wick_data_tables WHERE slug COLLATE BINARY=? AND created_by COLLATE BINARY=? AND mode COLLATE BINARY='strict'`, r.Slug, r.OwnerID).Scan(&schema); err != nil || Digest([]byte(schema)) != r.ExpectedSchemaDigest {
		return nil, ErrInventoryShape
	}
	var shape struct {
		Mode   string `json:"mode"`
		Access struct {
			RowFilter string `json:"row_filter"`
		} `json:"access"`
		Columns []struct {
			ID     string `json:"id"`
			Type   string `json:"type"`
			System bool   `json:"system"`
		} `json:"columns"`
	}
	if json.Unmarshal([]byte(schema), &shape) != nil || (shape.Mode != "" && shape.Mode != "strict") ||
		(shape.Access.RowFilter != "" && shape.Access.RowFilter != "none") {
		return nil, ErrInventoryShape
	}
	types := make(map[string]string)
	for _, c := range shape.Columns {
		if c.ID == "" {
			if !c.System {
				return nil, ErrInventoryShape
			}
			continue
		}
		if _, ok := types[c.ID]; ok || c.System || !validScalarColumnID(c.ID) {
			return nil, ErrInventoryShape
		}
		types[c.ID] = c.Type
	}
	for _, col := range cols {
		if types[col] != "bool" && types[col] != "int" {
			return nil, ErrInventoryShape
		}
	}
	return types, nil
}

func copyScalarRow(ctx context.Context, src, dst *sql.Tx, slug string, id int64, cols []string, kinds map[string]string) error {
	var n int
	if err := src.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_data_table_rows WHERE table_slug COLLATE BINARY=? AND id=?`, slug, id).Scan(&n); err != nil || n != 1 {
		return ErrInventoryShape
	}
	if _, err := dst.ExecContext(ctx, "INSERT INTO sync_scalar_rows VALUES(?)", id); err != nil {
		return ErrInventoryShape
	}
	for _, col := range cols {
		var kind string
		var value int64
		// A bounded JSON object, unique selected key, and exact JSON scalar
		// types are enforced. No source JSON, default, or unselected cell is
		// ever copied into the destination file.
		p := "$." + col
		err := src.QueryRowContext(ctx, `WITH bounded(doc) AS MATERIALIZED (
			SELECT CASE WHEN length(CAST(data AS BLOB)) <= 262144 AND json_valid(data) THEN data END
			FROM main.wick_data_table_rows WHERE table_slug COLLATE BINARY=? AND id=?
		) SELECT json_type(doc,?),json_extract(doc,?) FROM bounded
		WHERE json_type(doc)='object' AND (SELECT count(*) FROM json_each(doc) WHERE key COLLATE BINARY=?)=1`,
			slug, id, p, p, col).Scan(&kind, &value)
		declared := kinds[col]
		if err != nil || (declared == "bool" && kind != "true" && kind != "false") || (declared == "int" && kind != "integer") {
			return ErrInventoryShape
		}
		if _, err := dst.ExecContext(ctx, "INSERT INTO sync_scalar_cells VALUES(?,?,?,?)", id, col, declared, value); err != nil {
			return ErrInventoryShape
		}
	}
	return nil
}
