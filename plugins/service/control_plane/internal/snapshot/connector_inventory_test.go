package snapshot

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConnectorInventoryOnlyAuthorizedRelationalProjection(t *testing.T) {
	ctx := context.Background()
	scratch := offlineMemoryScratch(t)
	file := filepath.Join(t.TempDir(), "source.sqlite")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
 CREATE TABLE connectors(id TEXT PRIMARY KEY COLLATE NOCASE,key TEXT,disabled INTEGER,label TEXT);
 CREATE TABLE connector_operations(connector_id TEXT COLLATE NOCASE,operation_key TEXT,enabled INTEGER,admin_only INTEGER,system_disabled INTEGER, system_disabled_reason TEXT);
 CREATE TABLE configs(owner TEXT,value TEXT);
 CREATE TABLE connector_accounts(access_token TEXT);
 CREATE TABLE history(value TEXT);
 INSERT INTO connectors VALUES ('A','github',0,'exclude-free-text'),('B','not-authorized-kind',0,'ignored');
 INSERT INTO connector_operations VALUES ('A','list',1,0,0,'exclude-operation-text'),('a','case-excluded',1,0,0,''),('B','admin',0,1,0,'');
 INSERT INTO configs VALUES ('connector:A','exclude-config-value');
 INSERT INTO connector_accounts VALUES ('exclude-account-token');
 INSERT INTO history VALUES ('exclude-history');
 PRAGMA secure_delete=OFF;
 INSERT INTO history VALUES ('exclude-deleted-content');
 DELETE FROM history WHERE value='exclude-deleted-content';
 `)
	if err != nil {
		t.Fatal(err)
	}
	req := ConnectorInventoryRequest{Scope: Scope{Workspace: "workspace", SourceNode: "node", Dataset: ConnectorInventoryDataset, Generation: 1, KeyVersion: 1}, Source: file, Scratch: scratch, ConnectorIDs: []string{"A"}}
	auth := func(_ context.Context, r ConnectorInventoryRequest) error {
		if r.Scope != req.Scope || r.Source != req.Source || len(r.ConnectorIDs) != 1 || r.ConnectorIDs[0] != "A" {
			return ErrInventoryScope
		}
		return nil
	}
	image, err := ExportConnectorInventory(ctx, req, auth)
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{17}, 32)
	encrypted, err := CaptureConnectorInventorySealed(ctx, req, key, auth)
	if err != nil || bytes.Contains(encrypted, []byte("sync_connector_inventory")) {
		t.Fatalf("metadata was not sealed: %v", err)
	}
	plain, err := Open(key, req.Scope, encrypted)
	if err != nil || !bytes.Equal(plain, image) {
		t.Fatalf("sealed inventory round trip: %v", err)
	}
	clear(plain)
	full := req.Scope
	full.Dataset = "all"
	if _, err := Open(key, full, encrypted); err == nil {
		t.Fatal("inventory envelope accepted under full database scope")
	}
	for _, forbidden := range []string{"exclude-free-text", "exclude-operation-text", "case-excluded", "exclude-config-value", "exclude-account-token", "exclude-history", "exclude-deleted-content", "not-authorized-kind"} {
		if bytes.Contains(image, []byte(forbidden)) {
			t.Fatalf("forbidden bytes present: %s", forbidden)
		}
	}
	out := filepath.Join(t.TempDir(), "inventory.sqlite")
	if err = os.WriteFile(out, image, 0600); err != nil {
		t.Fatal(err)
	}
	inventory, err := sql.Open("sqlite", out)
	if err != nil {
		t.Fatal(err)
	}
	defer inventory.Close()
	var count int
	if err := inventory.QueryRow("SELECT count(*) FROM sync_operation_inventory WHERE connector_id='A' AND op='list'").Scan(&count); err != nil || count != 1 {
		t.Fatal("selected relationship absent")
	}
	if err := inventory.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table'").Scan(&count); err != nil || count != 2 {
		t.Fatal("extra tables in export")
	}
	calls := 0
	if _, err := ExportConnectorInventory(ctx, req, func(_ context.Context, _ ConnectorInventoryRequest) error {
		calls++
		if calls > 1 {
			return ErrInventoryScope
		}
		return nil
	}); !errors.Is(err, ErrInventoryScope) {
		t.Fatalf("revocation not enforced: %v", err)
	}
	wrong := req
	wrong.ConnectorIDs = []string{"a"}
	if _, err := ExportConnectorInventory(ctx, wrong, func(context.Context, ConnectorInventoryRequest) error { return nil }); !errors.Is(err, ErrInventoryShape) {
		t.Fatalf("case alias accepted: %v", err)
	}
}
