package syncplan

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewSQLite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "wick?#fixture.db")
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(file)}
	if !strings.HasPrefix(uri.Path, "/") {
		uri.Path = "/" + uri.Path
	}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE connectors(id, config);
		INSERT INTO connectors VALUES (1,'example-not-for-json');
		CREATE TABLE connector_accounts(id, credential);
		INSERT INTO connector_accounts VALUES (1,'example-not-for-json');
		CREATE TABLE connector_runs(id);
		CREATE TABLE "odd""table"(id);
		CREATE TABLE users(id);
		CREATE VIEW accidental_view AS SELECT * FROM connector_accounts;
	`)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		selection  Selection
		want       map[string]bool
		review     bool
		credential bool
	}{
		{"default", Selection{}, map[string]bool{"connectors": true, "connector_accounts": true, "users": true}, true, true},
		{"connectors", Selection{Mode: Connector}, map[string]bool{"connectors": true, "connector_accounts": true}, true, true},
		{"custom_dependency", Selection{Mode: Custom, Include: []string{"connector_accounts"}}, map[string]bool{"connectors": true, "connector_accounts": true}, true, true},
		{"full", Selection{Mode: All}, map[string]bool{"connectors": true, "connector_accounts": true, "connector_runs": true, "odd\"table": true, "users": true}, true, true},
		{"selected_new_table", Selection{Mode: Custom, Include: []string{"odd\"table"}}, map[string]bool{"odd\"table": true}, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := Preview(context.Background(), file, tc.selection, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Tables) != 5 || plan.RequiresReview != tc.review || plan.IncludesConnectorCredentials != tc.credential {
				t.Fatalf("unexpected plan: %+v", plan)
			}
			if tc.credential && (!plan.RequiresOwnerMapping || !plan.RequiresAccessPolicyMapping) {
				t.Fatal("connector scope must require owner and ACL mapping")
			}
			if tc.credential && tc.selection.Mode != All && !plan.RequiresConnectorConfigProjection {
				t.Fatal("filtered connector scope must require row-level config projection")
			}
			for _, table := range plan.Tables {
				if tc.want[table.Name] != table.Selected || (table.Rows != nil) != table.Selected {
					t.Errorf("unexpected table: %+v", table)
				}
				if table.Selected && table.Name == "connector_accounts" && *table.Rows != 1 {
					t.Error("preview does not see accounts in WAL")
				}
			}
			data, err := json.Marshal(plan)
			if err != nil || strings.Contains(string(data), "example-not-for-json") {
				t.Fatal("preview must not contain fixture values")
			}
		})
	}
	if _, err := Preview(context.Background(), file, Selection{Mode: Custom, Include: []string{"connector_accounts"}, Exclude: []string{"connectors"}}, false); err == nil {
		t.Fatal("explicit exclusions must not silently break dependencies")
	}
}

func TestPreviewDoesNotCreateMissingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	if _, err := Preview(context.Background(), path, Selection{}, false); err == nil {
		t.Fatal("expected missing database error")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read-only preview unexpectedly changed filesystem: %v", err)
	}
}

func TestInvalidSelections(t *testing.T) {
	for _, s := range []Selection{
		{Mode: "typo"}, {Mode: Custom}, {Mode: All, Exclude: []string{"users"}},
		{Mode: Custom, Include: []string{"typo"}},
		{Mode: Custom, Include: []string{"connector_accounts"}},
	} {
		if _, err := resolve([]string{"connector_accounts", "users"}, s); err == nil {
			t.Errorf("accepted invalid selection: %+v", s)
		}
	}
}

func TestScopedFiltersAndSensitiveConfiguration(t *testing.T) {
	names := []string{"history", "connector_runs", "configs"}
	if _, err := resolve(names, Selection{Mode: Custom, Include: []string{"history"}}); err == nil {
		t.Fatal("ambiguous table/group filter was accepted")
	}
	if _, err := resolve(names, Selection{Mode: Custom, Include: []string{"group:worker_runs"}}); err == nil {
		t.Fatal("empty include group was accepted")
	}
	p, err := resolve(names, Selection{Mode: Custom, Include: []string{"group:history", "table:configs"}})
	if err != nil || !p.IncludesSensitiveConfiguration || p.Tables[0].Selected || !p.Tables[1].Selected || !p.Tables[2].Selected {
		t.Fatalf("unexpected scoped filter result: %+v, %v", p, err)
	}
}
