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

func TestDataTableScalarContentBoundaries(t *testing.T) {
	ctx := context.Background()
	scratch := offlineMemoryScratch(t)
	path := filepath.Join(t.TempDir(), "source.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema := `{"mode":"strict","columns":[{"id":"c1","type":"bool"},{"id":"c2","type":"int"},{"id":"c3","type":"string"}]}`
	_, err = db.Exec(`
 CREATE TABLE wick_data_tables(slug TEXT PRIMARY KEY,created_by TEXT,mode TEXT,schema_json TEXT);
 CREATE TABLE wick_data_table_rows(table_slug TEXT,id INTEGER,data TEXT,PRIMARY KEY(table_slug,id));
 INSERT INTO wick_data_tables VALUES('metrics','owner-a','strict',?),('other','owner-b','strict',?);
 INSERT INTO wick_data_table_rows VALUES
 ('metrics',1,'{"c1":true,"c2":4242,"c3":"private-selected-row"}'),
 ('metrics',2,'{"c1":false,"c2":84,"c3":"private-unauthorized-row"}'),
 ('metrics',3,'{"c1":true,"c1":false,"c2":42}'),
 ('other',1,'{"c1":true,"c2":88,"c3":"private-other-table"}');`, schema, schema)
	if err != nil {
		t.Fatal(err)
	}
	req := DataTableScalarRequest{Scope: Scope{Workspace: "demo", Dataset: DataTableScalarDataset, SourceNode: "node", Generation: 1, KeyVersion: 1},
		Source: path, Scratch: scratch, Slug: "metrics", OwnerID: "owner-a", ExpectedSchemaDigest: Digest([]byte(schema)),
		RowIDs: []int64{1}, ReviewedColumns: []string{"c1", "c2"}, Include: []string{"c2"}}
	allow := func(_ context.Context, r DataTableScalarRequest) error {
		if r.Scope != req.Scope || r.Source != req.Source || r.OwnerID != req.OwnerID || r.Slug != req.Slug ||
			r.ExpectedSchemaDigest != req.ExpectedSchemaDigest || len(r.RowIDs) != 1 || r.RowIDs[0] != 1 {
			return ErrInventoryScope
		}
		return nil
	}
	for _, exclude := range []bool{false, true} {
		r := cloneScalarRequest(req)
		if exclude {
			r.Include = nil
			r.Exclude = []string{"c1"}
		}
		image, err := ExportDataTableScalars(ctx, r, allow)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(image, []byte("private-")) || bytes.Contains(image, []byte("schema_json")) {
			t.Fatal("private metadata or row contents leaked")
		}
		target := filepath.Join(t.TempDir(), "readback.sqlite")
		if err := os.WriteFile(target, image, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := sql.Open("sqlite", target)
		if err != nil {
			t.Fatal(err)
		}
		var id, n, value int
		var col string
		err = out.QueryRow("SELECT row_id,column_id,value FROM sync_scalar_cells").Scan(&id, &col, &value)
		if err != nil || id != 1 || col != "c2" || value != 4242 {
			t.Fatal("approved content failed to round-trip")
		}
		if err := out.QueryRow("SELECT count(*) FROM sync_scalar_cells").Scan(&n); err != nil || n != 1 {
			t.Fatal("extra row or cell exported")
		}
		out.Close()
	}
	denied := cloneScalarRequest(req)
	denied.RowIDs = []int64{2}
	if data, err := ExportDataTableScalars(ctx, denied, allow); !errors.Is(err, ErrInventoryScope) || data != nil {
		t.Fatal("unauthorized row exported")
	}
	denied = cloneScalarRequest(req)
	denied.Include = []string{"c3"}
	if data, err := ExportDataTableScalars(ctx, denied, allow); !errors.Is(err, ErrInventoryScope) || data != nil {
		t.Fatal("column outside review exported")
	}
	fakeProof := func(context.Context, DataTableScalarRequest) error { return nil }
	denied = cloneScalarRequest(req)
	denied.RowIDs = []int64{3}
	denied.Include = []string{"c1"}
	if data, err := ExportDataTableScalars(ctx, denied, fakeProof); !errors.Is(err, ErrInventoryShape) || data != nil {
		t.Fatal("duplicate cell accepted")
	}
	denied = cloneScalarRequest(req)
	denied.OwnerID = "owner-b"
	if data, err := ExportDataTableScalars(ctx, denied, fakeProof); !errors.Is(err, ErrInventoryShape) || data != nil {
		t.Fatal("database owner mismatch accepted")
	}
	if _, err := db.Exec("DROP TABLE wick_data_table_rows"); err != nil {
		t.Fatal(err)
	}
	if data, err := ExportDataTableScalars(ctx, req, allow); !errors.Is(err, ErrInventoryShape) || data != nil {
		t.Fatal("missing schema fell back to another capture")
	}
}
