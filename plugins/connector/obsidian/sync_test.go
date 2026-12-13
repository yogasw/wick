package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSyncChecksMetadataOnly(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutation: %s", r.Method)
		}
		var response string
		switch r.URL.Path {
		case "/repos/test/vault":
			response = `{"default_branch":"main","visibility":"private"}`
		case "/repos/test/vault/branches/main":
			response = `{"commit":{"sha":"test-sha"}}`
		case "/repos/test/vault/git/trees/test-sha":
			response = `{"tree":[{"path":"Notes/Daily/2026-12-14.md","type":"blob","mode":"100644","size":20}]}`
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()

	v, err := newVault(server.Client(), Config{
		Repository: "test/vault", Token: "private-test-token", VaultFolder: "Notes",
		DailyFolder: "Daily", Timezone: "Asia/Jakarta",
	})
	if err != nil {
		t.Fatal(err)
	}
	v.base = server.URL + "/repos/test/vault"
	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	status, err := v.checkSync(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if status.Note != "Notes/Daily/2026-12-14.md" || status.NoteStatus != "present on GitHub" ||
		status.Commit != "test-sha" || status.Visibility != "private" {
		t.Fatalf("unexpected sync status: %+v", status)
	}

	status.Branch = "<script>alert(1)</script>"
	var out bytes.Buffer
	if err := syncPanel.Execute(&out, status); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "<script>") || strings.Contains(out.String(), v.token) {
		t.Fatalf("unexpected unsafe HTML: %s", out.String())
	}
}
