package snapshot

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

const RelationalInventoryDataset = "relational_inventory_v1"
const (
	InventoryDefault    = "default"
	InventoryExclude    = "exclude"
	InventoryCustom     = "custom"
	InventoryWorkflows  = "workflow_metadata"
	InventoryDataTables = "table_metadata"
)

type RelationalInventoryRequest struct {
	Scope                   Scope
	Source, Scratch, Mode   string
	Include, Exclude        []string
	WorkflowIDs, TableSlugs []string
}

type RelationalInventoryResult struct {
	Image  []byte
	Groups []string
	// Partial is always true: this state is not a restorable Wick database.
	Partial bool
}

// RelationalInventoryAuthorizer must check exact workflow IDs and table
// slugs against authoritative source/destination ACLs and scope, not trust
// the preview, request body or a table-wide permission.
type RelationalInventoryAuthorizer func(context.Context, RelationalInventoryRequest) error

func ExportRelationalInventory(ctx context.Context, r RelationalInventoryRequest, auth RelationalInventoryAuthorizer) (out RelationalInventoryResult, retErr error) {
	groups, err := inventoryGroups(r)
	if err != nil || auth == nil || r.Scope.Dataset != RelationalInventoryDataset || !filepath.IsAbs(r.Source) || !filepath.IsAbs(r.Scratch) {
		return out, ErrInventoryScope
	}
	if _, err = associatedData(r.Scope); err != nil {
		return out, ErrInventoryScope
	}
	r = cloneRelationalRequest(r)
	check := func() error {
		if ctx.Err() != nil || auth(ctx, cloneRelationalRequest(r)) != nil {
			return ErrInventoryScope
		}
		return nil
	}
	if err = check(); err != nil {
		return out, err
	}
	src, err := sql.Open("sqlite", inventoryURI(r.Source, "mode=ro&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=temp_store(2)"))
	if err != nil {
		return out, ErrInventoryShape
	}
	defer src.Close()
	s, err := src.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, ErrInventoryShape
	}
	defer s.Rollback()

	dir, err := os.MkdirTemp(r.Scratch, "wick-relational-inventory-")
	if err != nil {
		return out, ErrInventoryShape
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			clear(out.Image)
			out = RelationalInventoryResult{}
			retErr = errors.Join(retErr, ErrInventoryShape)
		}
	}()
	if verifyMemoryScratch(dir) != nil {
		return out, ErrInventoryShape
	}
	path := filepath.Join(dir, "inventory.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil || f.Close() != nil {
		return out, ErrInventoryShape
	}
	dst, err := sql.Open("sqlite", inventoryURI(path, "mode=rw&_pragma=foreign_keys(1)&_pragma=trusted_schema(0)&_pragma=temp_store(2)"))
	if err != nil {
		return out, ErrInventoryShape
	}
	defer dst.Close()
	dst.SetMaxOpenConns(1)
	if _, err = dst.ExecContext(ctx, "PRAGMA page_size = 4096; PRAGMA max_page_count = 8192; PRAGMA journal_mode = DELETE"); err != nil {
		return out, ErrInventoryShape
	}
	d, err := dst.BeginTx(ctx, nil)
	if err != nil {
		return out, ErrInventoryShape
	}
	defer d.Rollback()
	for _, group := range groups {
		p := inventoryProjectionFor(group, r)
		if err := p.copy(ctx, s, d); err != nil {
			return out, err
		}
	}
	if d.Commit() != nil {
		return out, ErrInventoryShape
	}
	schema, err := OfflineSchemaDigest(ctx, dst)
	if err != nil || dst.Close() != nil || verifyOfflineSQLite(ctx, path, schema) != nil {
		return out, ErrInventoryShape
	}
	if err = check(); err != nil {
		return out, err
	}
	stat, err := os.Stat(path)
	if err != nil || stat.Size() > maxImage {
		return out, ErrInventoryShape
	}
	image, err := os.ReadFile(path)
	if err != nil || verifyImage(image) != nil {
		clear(image)
		return out, ErrInventoryShape
	}
	return RelationalInventoryResult{Image: image, Groups: groups, Partial: true}, nil
}

func cloneRelationalRequest(r RelationalInventoryRequest) RelationalInventoryRequest {
	r.Include = slices.Clone(r.Include)
	r.Exclude = slices.Clone(r.Exclude)
	r.WorkflowIDs = slices.Clone(r.WorkflowIDs)
	r.TableSlugs = slices.Clone(r.TableSlugs)
	return r
}

func inventoryGroups(r RelationalInventoryRequest) ([]string, error) {
	valid := func(s string) bool { return s == InventoryWorkflows || s == InventoryDataTables }
	check := func(values []string) bool {
		return len(values) <= 2 && !hasInventoryDuplicates(values) && !slices.ContainsFunc(values, func(v string) bool { return !valid(v) })
	}
	if !check(r.Include) || !check(r.Exclude) {
		return nil, ErrInventoryScope
	}
	var groups []string
	switch r.Mode {
	case InventoryDefault:
		if len(r.Include)+len(r.Exclude) != 0 {
			return nil, ErrInventoryScope
		}
		groups = []string{InventoryWorkflows, InventoryDataTables}
	case InventoryExclude:
		if len(r.Include) != 0 || len(r.Exclude) == 0 {
			return nil, ErrInventoryScope
		}
		for _, g := range []string{InventoryWorkflows, InventoryDataTables} {
			if !slices.Contains(r.Exclude, g) {
				groups = append(groups, g)
			}
		}
	case InventoryCustom:
		if len(r.Include) == 0 || len(r.Exclude) != 0 {
			return nil, ErrInventoryScope
		}
		groups = slices.Clone(r.Include)
		slices.Sort(groups)
	default:
		return nil, ErrInventoryScope
	}
	if len(groups) == 0 ||
		!validateInventorySelection(slices.Contains(groups, InventoryWorkflows), r.WorkflowIDs, 64) ||
		!validateInventorySelection(slices.Contains(groups, InventoryDataTables), r.TableSlugs, 80) {
		return nil, ErrInventoryScope
	}
	return groups, nil
}

func hasInventoryDuplicates(values []string) bool {
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v] {
			return true
		}
		seen[v] = true
	}
	return false
}

func validateInventorySelection(selected bool, ids []string, maxID int) bool {
	return selected == (len(ids) > 0) && len(ids) <= 128 && !hasInventoryDuplicates(ids) &&
		!slices.ContainsFunc(ids, func(v string) bool { return !validIdentifier(v) || len(v) > maxID })
}

type inventoryProjection struct {
	ids                                                                                     []string
	parentTable, childTable, ddl, parentCheck, parents, children, insertParent, insertChild string
	parentColumns, childColumns                                                             int
}

func inventoryProjectionFor(group string, r RelationalInventoryRequest) inventoryProjection {
	if group == InventoryWorkflows {
		return inventoryProjection{
			ids: r.WorkflowIDs, parentTable: "workflows", childTable: "workflow_test_cases",
			ddl: `CREATE TABLE sync_workflow_inventory(id TEXT PRIMARY KEY NOT NULL, source_enabled INTEGER NOT NULL CHECK(source_enabled IN(0,1)), version INTEGER NOT NULL CHECK(version>=0)) STRICT;
   CREATE TABLE sync_workflow_test_inventory(workflow_id TEXT NOT NULL REFERENCES sync_workflow_inventory(id), test_id INTEGER NOT NULL CHECK(test_id>0), PRIMARY KEY(workflow_id,test_id)) STRICT;`,
			parentCheck:  `SELECT count(*) FROM main.workflows WHERE id COLLATE BINARY=?`,
			parents:      `SELECT id,CASE WHEN typeof(enabled)='integer' THEN enabled END,CASE WHEN typeof(version)='integer' THEN version END FROM main.workflows WHERE id COLLATE BINARY=?`,
			children:     `SELECT workflow_id,CASE WHEN typeof(id)='integer' THEN id END FROM main.workflow_test_cases WHERE workflow_id COLLATE BINARY=? LIMIT 4097`,
			insertParent: "INSERT INTO sync_workflow_inventory VALUES(?,?,?)", insertChild: "INSERT INTO sync_workflow_test_inventory VALUES(?,?)", parentColumns: 3, childColumns: 2,
		}
	}
	return inventoryProjection{
		ids: r.TableSlugs, parentTable: "wick_data_tables", childTable: "wick_data_table_rows",
		ddl: `CREATE TABLE sync_data_table_inventory(slug TEXT PRIMARY KEY NOT NULL, mode TEXT NOT NULL CHECK(mode IN('strict','lax'))) STRICT;
  CREATE TABLE sync_data_table_row_inventory(table_slug TEXT NOT NULL REFERENCES sync_data_table_inventory(slug), row_id INTEGER NOT NULL CHECK(row_id>0), PRIMARY KEY(table_slug,row_id)) STRICT;`,
		parentCheck:  `SELECT count(*) FROM main.wick_data_tables WHERE slug COLLATE BINARY=?`,
		parents:      `SELECT slug,CASE WHEN mode COLLATE BINARY IN('strict','lax') THEN mode END FROM main.wick_data_tables WHERE slug COLLATE BINARY=?`,
		children:     `SELECT table_slug,CASE WHEN typeof(id)='integer' THEN id END FROM main.wick_data_table_rows WHERE table_slug COLLATE BINARY=? LIMIT 4097`,
		insertParent: "INSERT INTO sync_data_table_inventory VALUES(?,?)", insertChild: "INSERT INTO sync_data_table_row_inventory VALUES(?,?)", parentColumns: 2, childColumns: 2,
	}
}

func (p inventoryProjection) copy(ctx context.Context, s, d *sql.Tx) error {
	var n int
	if err := s.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_list WHERE "schema"='main' AND type='table' AND name COLLATE BINARY IN (?,?)`, p.parentTable, p.childTable).Scan(&n); err != nil || n != 2 {
		return ErrInventoryShape
	}
	if _, err := d.ExecContext(ctx, p.ddl); err != nil {
		return ErrInventoryShape
	}
	for _, id := range p.ids {
		if err := s.QueryRowContext(ctx, p.parentCheck, id).Scan(&n); err != nil || n != 1 {
			return ErrInventoryShape
		}
		if err := copyInventoryRows(ctx, s, d, id, p.parents, p.insertParent, p.parentColumns, 1); err != nil {
			return err
		}
		if err := copyInventoryRows(ctx, s, d, id, p.children, p.insertChild, p.childColumns, 4096); err != nil {
			return err
		}
	}
	return nil
}

func copyInventoryRows(ctx context.Context, s, d *sql.Tx, id, query, insert string, columns, limit int) error {
	rows, err := s.QueryContext(ctx, query, id)
	if err != nil {
		return ErrInventoryShape
	}
	defer rows.Close()
	values := make([]any, columns)
	destinations := make([]any, columns)
	for i := range values {
		destinations[i] = &values[i]
	}
	count := 0
	for rows.Next() {
		count++
		if count > limit || rows.Scan(destinations...) != nil || values[0] != id {
			return ErrInventoryShape
		}
		if _, err := d.ExecContext(ctx, insert, values...); err != nil {
			return ErrInventoryShape
		}
	}
	if rows.Err() != nil {
		return ErrInventoryShape
	}
	return nil
}
