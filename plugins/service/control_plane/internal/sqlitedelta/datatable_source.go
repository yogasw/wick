package sqlitedelta

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
)

var ErrSourceShape = errors.New("sqlite delta source no longer matches the reviewed Data Table")

const maxSourceRow = 256 << 10

// DataTableMutationTx is the existing source writer's transaction handle. The
// callback is trusted Go code, not an SQL input API. It must not issue
// transaction-control statements or mutate another table or undeclared row.
type DataTableMutationTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// DataTableSourceTx is the same transaction connection used by a co-located
// source writer, such as GORM's transaction ConnPool. The caller owns commit
// and MUST roll back the source transaction if capture returns an error.
type DataTableSourceTx interface {
	DataTableMutationTx
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type dataTableMutationTx struct{ tx DataTableSourceTx }

func (t dataTableMutationTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(ctx, query, args...)
}

func (t dataTableMutationTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(ctx, query, args...)
}

// DataTableWriteAuthorizer independently checks the live owner, receiver,
// schema, exact rows and projection. It must not treat a stored baseline,
// owner field, or the caller's claims as authorization.
type DataTableWriteAuthorizer func(context.Context, Scope, []int64) error

// CaptureDataTableTransaction opts one trusted SQLite Data Table writer into
// delta capture. Existing writers are not intercepted. After review and
// baseline registration, pass stable IDs allocated or chosen by the caller and
// perform only those row mutations through write. A failed auth, mutation,
// projection, or append rolls back the source and outbox together. It installs
// no triggers on the Data Tables; only prior explicit outbox setup is supported.
func CaptureDataTableTransaction(ctx context.Context, db *sql.DB, scope Scope, ids []int64, auth DataTableWriteAuthorizer, write func(context.Context, DataTableMutationTx) error) error {
	if db == nil {
		return ErrScope
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := CaptureDataTableInTransaction(ctx, tx, scope, ids, auth, write); err != nil {
		return err
	}
	return tx.Commit()
}

// CaptureDataTableInTransaction has the same scope and callback contract as
// CaptureDataTableTransaction but never commits. The caller must execute
// write on the very same transaction represented by tx and roll it back on
// any error. It has no runtime activation or transport implications.
func CaptureDataTableInTransaction(ctx context.Context, tx DataTableSourceTx, scope Scope, ids []int64, auth DataTableWriteAuthorizer, write func(context.Context, DataTableMutationTx) error) error {
	if tx == nil || auth == nil || write == nil || len(ids) == 0 || len(ids) > maxEvents {
		return ErrScope
	}
	scope.Columns = slices.Clone(scope.Columns)
	s, err := scopeBytes(scope)
	if err != nil {
		return err
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	for i, id := range ids {
		if id <= 0 || (i > 0 && ids[i-1] == id) {
			return ErrScope
		}
	}
	check := func() error {
		copy := scope
		copy.Columns = slices.Clone(scope.Columns)
		return auth(ctx, copy, slices.Clone(ids))
	}
	if err := check(); err != nil {
		return err
	}
	var registered int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_cp_sqlitedelta_stream
 WHERE id=? AND scope=? AND baseline=?`, scope.Stream, s, scope.BaselineDigest).Scan(&registered); err != nil {
		return err
	}
	if registered != 1 {
		return ErrScope
	}
	if err := verifyDataTableSchema(ctx, tx, scope); err != nil {
		return err
	}
	before, err := dataTableImages(ctx, tx, scope, ids)
	if err != nil {
		return err
	}
	if err := write(ctx, dataTableMutationTx{tx}); err != nil {
		return err
	}
	if err := verifyDataTableSchema(ctx, tx, scope); err != nil {
		return err
	}
	after, err := dataTableImages(ctx, tx, scope, ids)
	if err != nil {
		return err
	}
	changes := make([]Change, 0, len(ids))
	for _, id := range ids {
		old, new := before[id], after[id]
		if new == nil {
			if old != nil {
				changes = append(changes, Change{RowID: id, Deleted: true})
			}
		} else if !maps.Equal(old, new) {
			changes = append(changes, Change{RowID: id, Values: new})
		}
	}
	if err := check(); err != nil {
		return err
	}
	if len(changes) > 0 {
		if err := Append(ctx, tx, scope, changes); err != nil {
			return err
		}
	}
	return nil
}

func verifyDataTableSchema(ctx context.Context, tx DataTableSourceTx, s Scope) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_list WHERE "schema"='main' AND type='table'
 AND name COLLATE BINARY IN('wick_data_tables','wick_data_table_rows')`).Scan(&n); err != nil || n != 2 {
		return ErrSourceShape
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_data_tables WHERE slug COLLATE BINARY=?`, s.Slug).Scan(&n); err != nil || n != 1 {
		return ErrSourceShape
	}
	var schema string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(schema_json AS BLOB)) <= 65536 THEN schema_json END
 FROM main.wick_data_tables WHERE slug COLLATE BINARY=? AND created_by COLLATE BINARY=? AND mode COLLATE BINARY='strict'`, s.Slug, s.Owner).Scan(&schema)
	if err != nil {
		return ErrSourceShape
	}
	d := sha256.Sum256([]byte(schema))
	if hex.EncodeToString(d[:]) != s.SchemaDigest {
		return ErrSourceShape
	}
	var meta struct {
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
	if json.Unmarshal([]byte(schema), &meta) != nil || (meta.Mode != "" && meta.Mode != "strict") ||
		(meta.Access.RowFilter != "" && meta.Access.RowFilter != "none") {
		return ErrSourceShape
	}
	columns := map[string]string{}
	for _, col := range meta.Columns {
		if col.ID == "" && col.System {
			continue
		}
		if col.System || !columnID.MatchString(col.ID) {
			return ErrSourceShape
		}
		if _, exists := columns[col.ID]; exists {
			return ErrSourceShape
		}
		columns[col.ID] = col.Type
	}
	for _, col := range s.Columns {
		if columns[col.ID] != col.Kind {
			return ErrSourceShape
		}
	}
	return nil
}

func dataTableImages(ctx context.Context, tx DataTableSourceTx, s Scope, ids []int64) (map[int64]map[string]int64, error) {
	images := make(map[int64]map[string]int64, len(ids))
	colKinds := make(map[string]string, len(s.Columns))
	for _, c := range s.Columns {
		colKinds[c.ID] = c.Kind
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(s.Columns)), ",")
	for _, id := range ids {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_data_table_rows
 WHERE table_slug COLLATE BINARY=? AND id=?`, s.Slug, id).Scan(&n); err != nil || n > 1 {
			return nil, ErrSourceShape
		}
		if n == 0 {
			continue
		}
		args := []any{maxSourceRow, s.Slug, id}
		for _, c := range s.Columns {
			args = append(args, c.ID)
		}
		rs, err := tx.QueryContext(ctx, `WITH bounded(doc) AS MATERIALIZED(
 SELECT CASE WHEN length(CAST(data AS BLOB))<=? AND json_valid(data) THEN data END
 FROM main.wick_data_table_rows WHERE table_slug COLLATE BINARY=? AND id=?
 ) SELECT cell.key,cell.type,CASE WHEN typeof(cell.atom)='integer' THEN cell.atom END
 FROM bounded,json_each(bounded.doc) AS cell
 WHERE json_type(bounded.doc)='object' AND cell.key COLLATE BINARY IN(`+placeholders+`)`, args...)
		if err != nil {
			return nil, ErrSourceShape
		}
		values, err := readProjectedRows(rs, colKinds)
		if err != nil {
			return nil, err
		}
		images[id] = values
	}
	return images, nil
}

func readProjectedRows(rs *sql.Rows, kinds map[string]string) (map[string]int64, error) {
	defer rs.Close()
	values := make(map[string]int64, len(kinds))
	for rs.Next() {
		var id, typ string
		var atom sql.NullInt64
		if rs.Scan(&id, &typ, &atom) != nil || !atom.Valid {
			return nil, ErrSourceShape
		}
		if _, seen := values[id]; seen {
			return nil, ErrSourceShape
		}
		switch {
		case kinds[id] == "int" && typ == "integer":
		case kinds[id] == "bool" && (typ == "true" || typ == "false"):
		default:
			return nil, ErrSourceShape
		}
		values[id] = atom.Int64
	}
	if rs.Err() != nil || len(values) != len(kinds) {
		return nil, ErrSourceShape
	}
	return values, nil
}
