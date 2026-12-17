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

func TestRelationalInventoryModesAndDataIsolation(t *testing.T) {
	ctx := context.Background()
	scratch := offlineMemoryScratch(t)
	srcPath := filepath.Join(t.TempDir(), "source.sqlite")
	source, err := sql.Open("sqlite", srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	_, err = source.Exec(`
 CREATE TABLE workflows(id TEXT PRIMARY KEY COLLATE NOCASE,enabled INTEGER,version INTEGER,body TEXT,env_values TEXT);
 CREATE TABLE workflow_versions(id INTEGER PRIMARY KEY,workflow_id TEXT COLLATE NOCASE,kind TEXT,body TEXT);
 CREATE TABLE workflow_test_cases(id INTEGER PRIMARY KEY,workflow_id TEXT COLLATE NOCASE,name TEXT,body TEXT);
 CREATE TABLE wick_data_tables(slug TEXT PRIMARY KEY COLLATE NOCASE,mode TEXT,schema_json TEXT);
 CREATE TABLE wick_data_table_rows(table_slug TEXT COLLATE NOCASE,id INTEGER,data TEXT);
 CREATE TABLE mystery(secret TEXT);
 INSERT INTO workflows VALUES('W',1,4,'hidden_workflow_body','hidden_env'),('not-selected-workflow',0,1,'private','private');
 INSERT INTO workflow_versions VALUES(1,'W','published','hidden_revision'),(2,'w','published','alias');
 INSERT INTO workflow_test_cases VALUES(1,'W','hidden_test_name','hidden_test_body'),(2,'w','case','alias');
 INSERT INTO wick_data_tables VALUES('T','strict','hidden_schema'),('not-selected-table','lax','private');
 INSERT INTO wick_data_table_rows VALUES('T',1,'hidden_row_payload'),('t',2,'alias');
 INSERT INTO mystery VALUES('hidden_unknown');
 PRAGMA secure_delete=OFF;
 INSERT INTO mystery VALUES('hidden_freelist');
 DELETE FROM mystery WHERE secret='hidden_freelist';
 `)
	if err != nil {
		t.Fatal(err)
	}
	req := RelationalInventoryRequest{Scope: Scope{Workspace: "fixture", Dataset: RelationalInventoryDataset, SourceNode: "node", Generation: 1, KeyVersion: 1}, Source: srcPath, Scratch: scratch, Mode: InventoryDefault, WorkflowIDs: []string{"W"}, TableSlugs: []string{"T"}}
	allow := func(context.Context, RelationalInventoryRequest) error { return nil }
	for _, mode := range []string{InventoryDefault, InventoryExclude, InventoryCustom} {
		t.Run(mode, func(t *testing.T) {
			r := cloneRelationalRequest(req)
			r.Mode = mode
			if mode == InventoryExclude {
				r.Exclude = []string{InventoryDataTables}
				r.TableSlugs = nil
			}
			if mode == InventoryCustom {
				r.Include = []string{InventoryDataTables}
				r.WorkflowIDs = nil
			}
			got, err := ExportRelationalInventory(ctx, r, allow)
			if err != nil || !got.Partial {
				t.Fatalf("projection failed: %v", err)
			}
			for _, v := range []string{"hidden_", "not-selected", "mystery", "env_values", "schema_json"} {
				if bytes.Contains(got.Image, []byte(v)) {
					t.Fatalf("forbidden bytes %s", v)
				}
			}
			p := filepath.Join(t.TempDir(), "check.sqlite")
			if err := os.WriteFile(p, got.Image, 0600); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", p)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, group := range got.Groups {
				var count int
				table := "sync_workflow_test_inventory"
				if group == InventoryDataTables {
					table = "sync_data_table_row_inventory"
				}
				if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 1 {
					t.Fatalf("selected relationship absent or case alias copied: %d %v", count, err)
				}
			}
			var count int
			if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table'").Scan(&count); err != nil || count != 2*len(got.Groups) {
				t.Fatal("unexpected output tables")
			}
		})
	}
	bad := cloneRelationalRequest(req)
	bad.Mode = InventoryCustom
	bad.Include = []string{"configs"}
	if got, err := ExportRelationalInventory(ctx, bad, allow); !errors.Is(err, ErrInventoryScope) || got.Image != nil {
		t.Fatal("unknown group escaped scope")
	}
	calls := 0
	if got, err := ExportRelationalInventory(ctx, req, func(context.Context, RelationalInventoryRequest) error {
		calls++
		if calls > 1 {
			return ErrInventoryScope
		}
		return nil
	}); !errors.Is(err, ErrInventoryScope) || got.Image != nil {
		t.Fatal("revoked request returned an image")
	}
	if _, err = source.Exec("DROP TABLE workflow_test_cases; CREATE VIEW workflow_test_cases AS SELECT 1 AS id, 'W' AS workflow_id, 'draft' AS kind"); err != nil {
		t.Fatal(err)
	}
	if got, err := ExportRelationalInventory(ctx, req, allow); !errors.Is(err, ErrInventoryShape) || got.Image != nil {
		t.Fatal("unknown source shape escaped scope")
	}
}
