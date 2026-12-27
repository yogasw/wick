package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/yogasw/wick/pkg/safeexec"
)

// TestStructuredBrowserFixture is an opt-in real Chromium fixture. It creates
// only dummy transfers on a loopback test server; no external account, keys or
// production data are used. See README for the pinned Playwright invocation.
func TestStructuredBrowserFixture(t *testing.T) {
	if os.Getenv("WICK_SECURE_EXCHANGE_PLAYWRIGHT") == "" {
		t.Skip("set WICK_SECURE_EXCHANGE_PLAYWRIGHT to the local Playwright index.mjs")
	}
	s, h := setup(t)
	create := func(options map[string]any) Receipt {
		options["action"] = "create"
		options["direction"] = "to_shell"
		r, err := s.Control(t.Context(), "a", "https://wick.test", options)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	template := create(map[string]any{"mode": "template", "template": "ENV_KEY=\nOTHER="})
	form := create(map[string]any{
		"mode": "form", "output_format": "json",
		"fields_json": `[{"name":"API_KEY","label":"API key","type":"secret","required":true},{"name":"NOTE","label":"Notes","type":"textarea"}]`,
	})
	// Only the fixture injects its synthetic owner. The browser still uses
	// actual same-origin HTTP requests, current write capability and JS UI.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("User", "a")
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := safeexec.CommandContext(ctx, "node", "browser_fixture.mjs")
	cmd.Env = append(os.Environ(),
		"WICK_EXCHANGE_FIXTURE_URL="+server.URL,
		"WICK_EXCHANGE_FIXTURE_TEMPLATE="+template.ID,
		"WICK_EXCHANGE_FIXTURE_FORM="+form.ID,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("synthetic browser fixture failed: %v\n%s", err, output)
	}
	read := func(rec Receipt) (receivedFile, []byte) {
		got, err := s.receiveFile(t.Context(), "a", rec.ID, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(got.Path)
		if err != nil {
			t.Fatal(err)
		}
		return got, data
	}
	got, data := read(template)
	if got.Name != "response.env" || string(data) != "ENV_KEY=dummy-key\nOTHER=\"hello world\"\n" {
		t.Fatal("actual template did not produce expected ENV data")
	}
	got, data = read(form)
	var values map[string]string
	if got.Name != "response.json" || json.Unmarshal(data, &values) != nil ||
		values["API_KEY"] != "dummy-secret" || values["NOTE"] != "line one\nline two" {
		t.Fatal("actual form did not produce expected JSON data")
	}
}
