package main

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func fixtureDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "node.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range []string{
		"CREATE TABLE connectors (id TEXT PRIMARY KEY, key TEXT)",
		"CREATE TABLE connector_accounts (id TEXT PRIMARY KEY, connector_id TEXT)",
		"CREATE TABLE configs (owner TEXT, key TEXT, value TEXT)",
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func previewRequest(role string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/v1/sync/preview?mode=connector", nil)
	if role != "" {
		r.Header.Set("X-Wick-User-Role", role)
	}
	return r
}

func TestPreviewServiceAdminOnly(t *testing.T) {
	path := fixtureDB(t)
	cfg := map[string]string{cfgSQLitePath: path}
	h := previewHandler(func(k string) string { return cfg[k] })

	w := httptest.NewRecorder()
	h.ServeHTTP(w, previewRequest("admin"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"connector_accounts"`) {
		t.Fatalf("admin preview: %d %s", w.Code, w.Body.String())
	}
	for _, role := range []string{"user", ""} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, previewRequest(role))
		if w.Code != http.StatusForbidden {
			t.Fatalf("role %q got %d", role, w.Code)
		}
	}
}

func TestPreviewServiceNeedsAbsolutePath(t *testing.T) {
	for _, value := range []string{"", "relative/node.sqlite"} {
		h := previewHandler(func(string) string { return value })
		w := httptest.NewRecorder()
		h.ServeHTTP(w, previewRequest("admin"))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "preview_not_configured") {
			t.Fatalf("path %q: %d %s", value, w.Code, w.Body.String())
		}
	}
}

func TestPreviewCommand(t *testing.T) {
	path := fixtureDB(t)
	var out, errOut bytes.Buffer
	if rc := runPreview([]string{"-db", path, "-mode", "connector"}, &out, &errOut); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut.String())
	}
	if !strings.Contains(out.String(), `"connector_accounts"`) {
		t.Fatalf("unexpected plan: %s", out.String())
	}
	if rc := runPreview([]string{"-mode", "bogus", "-db", path}, &out, &errOut); rc == 0 {
		t.Fatal("invalid mode accepted")
	}
}

func TestManifest(t *testing.T) {
	m := Module()
	if m.Meta.Key != "control_plane" || len(m.Routes) != 2 || m.Meta.Name != "Wick Control Plane" || m.AdminPage != "/pairing" || m.Routes[0].Auth != "wick-admin" || m.Routes[1].Auth != "wick-admin" {
		t.Fatalf("unexpected manifest: %+v", m.Meta)
	}
}

func TestBackupV2AndLegacyDefaults(t *testing.T) {
	for v, want := range map[string]bool{"": true, "true": true, " false ": false, "false": false} {
		if got := backupV2On(v); got != want {
			t.Fatalf("backupV2On(%q)=%v want %v", v, got, want)
		}
	}
	for v, want := range map[string]bool{"": true, "false": true, "true": false, " true": false} {
		if got := legacySyncOffValue(v); got != want {
			t.Fatalf("legacySyncOffValue(%q)=%v want %v", v, got, want)
		}
	}
	for _, c := range Module().Configs {
		switch c.Key {
		case cfgBackupV2:
			if c.Value != "true" {
				t.Fatalf("backup_v2_runtime default %q", c.Value)
			}
		case cfgLegacySyncLoop:
			if c.Value != "false" {
				t.Fatalf("legacy_sync_loop default %q", c.Value)
			}
		}
	}
}
