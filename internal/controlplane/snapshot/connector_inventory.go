package snapshot

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const ConnectorInventoryDataset = "connector_inventory_v1"

var (
	ErrInventoryScope = errors.New("connector inventory scope not authorized")
	ErrInventoryShape = errors.New("unsupported connector inventory SQLite structure")
)

type ConnectorInventoryRequest struct {
	Scope        Scope
	Source       string
	Scratch      string
	ConnectorIDs []string
}

// ConnectorInventoryAuthorizer must authorize reading these exact connector
// instances and their operation inventory for this source/scope.
type ConnectorInventoryAuthorizer func(context.Context, ConnectorInventoryRequest) error

// ExportConnectorInventory exports only structural connector metadata in a
// new SQLite database. It is not a restorable Wick database or a credential
// export. The caller releases and clears the returned image after sealing.
func ExportConnectorInventory(ctx context.Context, req ConnectorInventoryRequest, authorize ConnectorInventoryAuthorizer) (image []byte, retErr error) {
	if !validInventoryRequest(req) || authorize == nil {
		return nil, ErrInventoryScope
	}
	req.ConnectorIDs = slices.Clone(req.ConnectorIDs)
	check := func() error {
		cp := req
		cp.ConnectorIDs = slices.Clone(req.ConnectorIDs)
		if ctx.Err() != nil || authorize(ctx, cp) != nil {
			return ErrInventoryScope
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	input, err := sql.Open("sqlite", inventoryURI(req.Source, "mode=ro&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=temp_store(2)"))
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer input.Close()
	rtx, err := input.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer rtx.Rollback()
	if err := checkInventorySource(ctx, rtx); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(req.Scratch, "wick-connector-inventory-")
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
	path := filepath.Join(dir, "inventory.sqlite")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, ErrInventoryShape
	}
	if file.Close() != nil {
		return nil, ErrInventoryShape
	}
	out, err := sql.Open("sqlite", inventoryURI(path, "mode=rw&_pragma=foreign_keys(1)&_pragma=trusted_schema(0)&_pragma=temp_store(2)"))
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer out.Close()
	out.SetMaxOpenConns(1)
	if _, err := out.ExecContext(ctx, "PRAGMA page_size = 4096; PRAGMA max_page_count = 8192; PRAGMA journal_mode = DELETE"); err != nil {
		return nil, ErrInventoryShape
	}
	tx, err := out.BeginTx(ctx, nil)
	if err != nil {
		return nil, ErrInventoryShape
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE sync_connector_inventory(id TEXT PRIMARY KEY NOT NULL, kind TEXT NOT NULL, source_disabled INTEGER NOT NULL CHECK(source_disabled IN(0,1))) STRICT;
		CREATE TABLE sync_operation_inventory(connector_id TEXT NOT NULL REFERENCES sync_connector_inventory(id),
			op TEXT NOT NULL, source_enabled INTEGER NOT NULL CHECK(source_enabled IN(0,1)),
			source_admin_only INTEGER NOT NULL CHECK(source_admin_only IN(0,1)),
			source_system_disabled INTEGER NOT NULL CHECK(source_system_disabled IN(0,1)),
			PRIMARY KEY(connector_id,op)) STRICT;`); err != nil {
		return nil, ErrInventoryShape
	}
	for _, id := range req.ConnectorIDs {
		if err := projectInventoryConnector(ctx, rtx, tx, id); err != nil {
			return nil, err
		}
	}
	if tx.Commit() != nil {
		return nil, ErrInventoryShape
	}
	schema, err := OfflineSchemaDigest(ctx, out)
	if err != nil || out.Close() != nil {
		return nil, ErrInventoryShape
	}
	if verifyOfflineSQLite(ctx, path, schema) != nil {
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

func inventoryURI(path, query string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: query}
	return u.String()
}

func validInventoryRequest(r ConnectorInventoryRequest) bool {
	if r.Scope.Dataset != ConnectorInventoryDataset || !filepath.IsAbs(r.Source) || !filepath.IsAbs(r.Scratch) ||
		len(r.ConnectorIDs) == 0 || len(r.ConnectorIDs) > 128 {
		return false
	}
	if _, err := associatedData(r.Scope); err != nil {
		return false
	}
	seen := make(map[string]bool, len(r.ConnectorIDs))
	for _, id := range r.ConnectorIDs {
		if !validIdentifier(id) || len(id) > 36 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func checkInventorySource(ctx context.Context, tx *sql.Tx) error {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_list
		WHERE "schema"='main' AND type='table'
		AND name COLLATE BINARY IN('connectors','connector_operations')`).Scan(&count)
	if err != nil || count != 2 {
		return ErrInventoryShape
	}
	return nil
}

func projectInventoryConnector(ctx context.Context, src, dst *sql.Tx, id string) error {
	var matches int
	if err := src.QueryRowContext(ctx, `SELECT count(*) FROM main.connectors WHERE id COLLATE BINARY = ?`, id).Scan(&matches); err != nil || matches != 1 {
		return ErrInventoryShape
	}
	var found, kind string
	var disabled int
	err := src.QueryRowContext(ctx, `SELECT id,CASE WHEN length(CAST(key AS BLOB))<=100 THEN key END,disabled FROM main.connectors
		WHERE id COLLATE BINARY = ?`, id).Scan(&found, &kind, &disabled)
	if err != nil || found != id || !validInventoryCode(kind) {
		return ErrInventoryShape
	}
	if _, err := dst.ExecContext(ctx, "INSERT INTO sync_connector_inventory VALUES(?,?,?)", id, kind, disabled); err != nil {
		return ErrInventoryShape
	}
	rows, err := src.QueryContext(ctx, `SELECT CASE WHEN length(CAST(operation_key AS BLOB))<=100 THEN operation_key END,enabled,admin_only,system_disabled FROM main.connector_operations
		WHERE connector_id COLLATE BINARY = ? LIMIT 4097`, id)
	if err != nil {
		return ErrInventoryShape
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var op string
		var enabled, admin, systemDisabled int
		count++
		if count > 4096 || rows.Scan(&op, &enabled, &admin, &systemDisabled) != nil || !validInventoryCode(op) {
			return ErrInventoryShape
		}
		if _, err := dst.ExecContext(ctx, "INSERT INTO sync_operation_inventory VALUES(?,?,?,?,?)", id, op, enabled, admin, systemDisabled); err != nil {
			return ErrInventoryShape
		}
	}
	if rows.Err() != nil {
		return ErrInventoryShape
	}
	return nil
}

func validInventoryCode(v string) bool {
	return len(v) > 0 && len(v) <= 100 && strings.IndexFunc(v, func(ch rune) bool {
		return !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-' || ch == '.')
	}) == -1
}

// CaptureConnectorInventorySealed returns only ciphertext under a distinct
// inventory scope. Full-image coordinator/restore still refuses that scope.
func CaptureConnectorInventorySealed(ctx context.Context, req ConnectorInventoryRequest, key []byte, authorize ConnectorInventoryAuthorizer) ([]byte, error) {
	if _, err := cipherFor(key); err != nil {
		return nil, err
	}
	req.ConnectorIDs = slices.Clone(req.ConnectorIDs)
	im, err := ExportConnectorInventory(ctx, req, authorize)
	if err != nil {
		return nil, err
	}
	defer clear(im)
	sealed, err := Seal(key, req.Scope, im)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || authorize(ctx, req) != nil {
		clear(sealed)
		return nil, ErrInventoryScope
	}
	return sealed, nil
}
