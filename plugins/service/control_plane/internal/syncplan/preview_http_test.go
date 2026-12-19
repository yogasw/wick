package syncplan

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnerPreviewUsesRealReadOnlySQLiteMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`
		CREATE TABLE connectors(id, cred);
		INSERT INTO connectors VALUES (1,'fixture-credential-not-a-response');
		CREATE TABLE connector_accounts(id, cred);
		INSERT INTO connector_accounts VALUES (1,'fixture-account-not-a-response');
		CREATE TABLE connector_runs(id);
		CREATE TABLE configs(key, value);
		INSERT INTO configs VALUES('synthetic','fixture-config-not-a-response');
		CREATE TABLE future_table(id);
	`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := OwnerPreviewHandler(path, func(r *http.Request) bool {
		return r.Header.Get("x-synthetic-owner") == "fixture-only"
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	call := func(method, path, fetchSite string, authorized bool) (int, string) {
		req, err := http.NewRequest(method, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			req.Header.Set("x-synthetic-owner", "fixture-only")
		}
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Header.Get("Cache-Control") != "private, no-store" ||
			resp.Header.Get("Access-Control-Allow-Origin") != "" ||
			resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected headers: %+v", resp.Header)
		}
		for _, forbidden := range []string{"fixture-credential-", "fixture-account-", "fixture-config-", path} {
			if strings.Contains(string(body), forbidden) {
				t.Fatal("response includes request path or secret")
			}
		}
		return resp.StatusCode, string(body)
	}
	for _, tc := range []struct {
		mode                                  string
		include, exclude                      []string
		selected                              map[string]bool
		classification, projection, sensitive bool
	}{
		{"exclude", nil, nil, map[string]bool{"connectors": true, "connector_accounts": true, "configs": true}, true, true, true},
		{"connector", nil, nil, map[string]bool{"connectors": true, "connector_accounts": true}, false, true, false},
		{"all", nil, nil, map[string]bool{"connectors": true, "connector_accounts": true, "configs": true, "future_table": true, "connector_runs": true}, true, false, true},
		{"custom", []string{"table:connector_accounts"}, []string{"table:connector_runs"}, map[string]bool{"connectors": true, "connector_accounts": true}, false, true, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			q := url.Values{"mode": []string{tc.mode}, "include": tc.include, "exclude": tc.exclude}
			code, body := call("GET", OwnerPreviewPath+"?"+q.Encode(), "same-origin", true)
			if code != 200 {
				t.Fatalf("%d: %s", code, body)
			}
			var report struct {
				Selection ownerPreviewQuery
				Plan      Plan
			}
			if err := json.Unmarshal([]byte(body), &report); err != nil {
				t.Fatal(err)
			}
			p := report.Plan
			if p.Mode != Mode(tc.mode) || p.Version != 1 || report.Selection.Mode != p.Mode ||
				p.RequiresTableClassification != tc.classification || p.RequiresConnectorConfigProjection != tc.projection ||
				p.IncludesSensitiveConfiguration != tc.sensitive || !p.RequiresOwnerMapping || !p.RequiresAccessPolicyMapping ||
				!p.IncludesConnectorCredentials || p.RequiresReview != (tc.classification || tc.projection) {
				t.Fatalf("%+v", p)
			}
			for _, table := range p.Tables {
				if table.Selected != tc.selected[table.Name] || table.Rows != nil {
					t.Fatalf("unexpected table: %+v", table)
				}
				if tc.mode == "custom" && table.Name == "connectors" && table.Reason != "dependency" {
					t.Fatalf("missing dependency: %+v", table)
				}
			}
			if tc.mode == "custom" && (len(report.Selection.Include) != 1 || report.Selection.Include[0] != tc.include[0] ||
				len(report.Selection.Exclude) != 1 || report.Selection.Exclude[0] != tc.exclude[0]) {
				t.Fatal("wrong echo")
			}
		})
	}
	for _, tc := range []struct {
		method, query, site string
		owner               bool
		status              int
	}{
		{"GET", "?mode=exclude", "", false, 403},
		{"GET", "?mode=exclude", "cross-site", true, 403},
		{"GET", "?mode=exclude", "same-site", true, 403},
		{"POST", "?mode=exclude", "", true, 405},
		{"GET", "?mode=exclude&db=other.sqlite", "", true, 400},
		{"GET", "?mode=exclude&count=1", "", true, 400},
		{"GET", "?mode=custom", "", true, 400},
		{"GET", "?mode=all&mode=exclude", "", true, 400},
		{"GET", "?mode=custom&include=table:a&exclude=table:a", "", true, 400},
		{"GET", "?mode=custom&include=table%3A%00", "", true, 400},
		{"GET", "?mode=custom&include=table:connectors&include=table:connectors", "", true, 400},
		{"GET", "?mode=custom&include=table:connector_accounts&exclude=table:connectors", "", true, 422},
		{"GET", "?mode=custom&include=table:no-such-table", "", true, 422},
	} {
		code, body := call(tc.method, OwnerPreviewPath+tc.query, tc.site, tc.owner)
		if code != tc.status {
			t.Fatalf("%+v got %d: %s", tc, code, body)
		}
		if strings.Contains(body, "tables") || strings.Contains(body, "sqlite") {
			t.Fatal("denied preview returned metadata")
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("preview modified the SQLite database", err)
	}
}

func TestOwnerPreviewCannotCreateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	if _, err := OwnerPreviewHandler(path, nil); err == nil {
		t.Fatal("unverified owner accepted")
	}
	h, err := OwnerPreviewHandler(path, func(*http.Request) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", OwnerPreviewPath+"?mode=exclude", nil))
	if r.Code != 422 || strings.Contains(r.Body.String(), path) {
		t.Fatal(r.Code, r.Body.String())
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created database", err)
	}
}
