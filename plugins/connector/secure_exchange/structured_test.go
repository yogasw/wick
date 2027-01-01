package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestStructuredTemplateValidation(t *testing.T) {
	for _, tc := range []struct{ dir, mode, format, template, fields string }{
		{"to_browser", "template", "", "TOKEN=", ""},
		{"share", "form", "", "", `[{"name":"TOKEN"}]`},
		{"to_shell", "template", "", "TOKEN=real-value", ""},
		{"to_shell", "template", "", "TOKEN=\ntoken=", ""},
		{"to_shell", "template", "", "bad-key=", ""},
		{"to_shell", "form", "", "", `[{"name":"TOKEN","default":"value"}]`},
		{"to_shell", "form", "", "", `[{"name":"TOKEN","value":"value"}]`},
		{"to_shell", "form", "", "", `[{"name":"TOKEN","type":"file"}]`},
		{"to_shell", "form", "exe", "", `[{"name":"TOKEN"}]`},
		{"to_shell", "standard", "", "TOKEN=", ""},
		{"to_shell", "template", "", strings.Repeat("a", 4097), ""},
		{"to_shell", "form", "", "", strings.Repeat("a", 16385)},
	} {
		if _, err := parseStructured(tc.dir, tc.mode, tc.format, tc.template, tc.fields); err == nil {
			t.Fatal("invalid structured options accepted")
		}
	}
	spec, err := parseStructured("to_shell", "template", "", " ENV_KEY=\nOTHER= \r\n", "")
	if err != nil || spec.Format != "env" || len(spec.Fields) != 2 || !spec.Fields[0].Required {
		t.Fatal("valid empty template rejected")
	}
}

func TestStructuredUploadAndPrivateReceive(t *testing.T) {
	s, h := setup(t)
	rec, err := s.Control(t.Context(), "a", "https://wick.test"+mount, map[string]any{
		"action": "create", "direction": "to_shell", "mode": "form", "output_format": "json",
		"fields_json": `[{"name":"TOKEN","label":"API token","type":"secret","required":true},{"name":"NOTE","type":"textarea"}]`,
	})
	if err != nil || rec.Mode != "form" || rec.OutputFormat != "json" || rec.Transfer == nil {
		t.Fatal("form receipt missing", err)
	}
	writer := inspect(t, h, "browser", rec.ID)
	if writer.Form == nil || writer.Form.Fields[0].Type != "secret" || writer.Key == "" {
		t.Fatal("authorized form metadata missing")
	}
	if call(h, "browser", "info", rec.ID, "", "", "b", nil).Code != 404 {
		t.Fatal("cross-account form disclosure")
	}
	if call(h, "public", "send", rec.ID, rec.Transfer.Key, "", "", []byte("{}")).Code != 404 {
		t.Fatal("read key can submit")
	}
	for _, invalid := range []string{
		`TOKEN=value`, `{}`, `{"TOKEN":"","NOTE":""}`,
		`{"TOKEN":"dummy","NOTE":"","EXTRA":"bad"}`,
		`{"TOKEN":"dummy","TOKEN":"duplicate","NOTE":""}`,
		`{"TOKEN":null,"NOTE":""}`, `{"TOKEN":3,"NOTE":""}`,
		`{"TOKEN":"line\nbreak","NOTE":""}`,
		`{"TOKEN":"dummy","NOTE":""} {}`,
	} {
		if got := call(h, "browser", "send", rec.ID, writer.Key, "", "a", []byte(invalid)); got.Code != 400 {
			t.Fatalf("invalid form returned %d", got.Code)
		}
	}
	if got := call(h, "browser", "send", rec.ID, writer.Key, "", "a", []byte(strings.Repeat("x", maxStructuredBytes+1))); got.Code != 413 {
		t.Fatal("structured size limit", got.Code)
	}
	payload := []byte(`{"TOKEN":"dummy-secret","NOTE":"first\nsecond"}`)
	if call(h, "browser", "send", rec.ID, writer.Key, "", "b", payload).Code != 404 {
		t.Fatal("cross-account upload")
	}
	if call(h, "browser", "send", rec.ID, random(), "", "a", payload).Code != 403 {
		t.Fatal("wrong key accepted")
	}
	if call(h, "browser", "send", rec.ID, writer.Key, "", "a", payload).Code != 204 {
		t.Fatal("valid form failed")
	}
	if call(h, "browser", "send", rec.ID, writer.Key, "", "a", payload).Code != 403 {
		t.Fatal("write replay")
	}
	var row Exchange
	if err := s.db.Take(&row, "id = ?", rec.ID).Error; err != nil || bytes.Contains(row.Payload, []byte("dummy-secret")) || strings.Contains(row.Envelope, "dummy-secret") {
		t.Fatal("plaintext stored")
	}
	status, err := s.Control(t.Context(), "a", "https://wick.test"+mount, map[string]any{"action": "status", "id": rec.ID})
	if err != nil || !status.Ready || status.Transfer != nil || status.Mode != "form" {
		t.Fatal("readiness incorrect")
	}
	if inspect(t, h, "browser", rec.ID).Form != nil {
		t.Fatal("completed writer still gets form")
	}
	got, err := s.receiveFile(t.Context(), "a", rec.ID, t.TempDir())
	if err != nil || got.Name != "response.json" {
		t.Fatal("private receive failed", err)
	}
	data, err := os.ReadFile(got.Path)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]string
	if json.Unmarshal(data, &values) != nil || values["TOKEN"] != "dummy-secret" || values["NOTE"] != "first\nsecond" {
		t.Fatal("serialized values changed")
	}
	meta, err := os.Stat(got.Path)
	if err != nil || meta.Mode().Perm() != 0600 {
		t.Fatal("private file permissions")
	}
	if call(h, "public", "take", rec.ID, rec.Transfer.Key, "", "", nil).Code != 404 {
		t.Fatal("one-use read replay")
	}
}

func TestTemplateEnvAndText(t *testing.T) {
	for _, format := range []string{"env", "txt"} {
		t.Run(format, func(t *testing.T) {
			s, h := setup(t)
			rec, err := s.Control(t.Context(), "a", "https://wick.test", map[string]any{"action": "create", "direction": "to_shell", "mode": "template", "template": "TOKEN=\nURL=", "output_format": format, "repeat": true})
			if err != nil || rec.Mode != "template" || rec.Once {
				t.Fatal("template receipt", err)
			}
			writer := inspect(t, h, "browser", rec.ID)
			payload := []byte(`{"TOKEN":"a=b c","URL":"https://example.test"}`)
			if call(h, "browser", "send", rec.ID, writer.Key, "", "a", payload).Code != 204 {
				t.Fatal("template upload")
			}
			for range 2 {
				got := call(h, "public", "take", rec.ID, rec.Transfer.Key, "", "", nil)
				if got.Code != 200 || got.Header().Get("X-Exchange-Name") != "response."+format ||
					got.Body.String() != "TOKEN=\"a=b c\"\nURL=https://example.test\n" {
					t.Fatal("formatted repeat transfer mismatch")
				}
			}
		})
	}
}

func TestMountedTransferInstructionsAndWrongRequests(t *testing.T) {
	s, _ := setup(t)
	previous := local
	local = func() (*Service, error) { return s, nil }
	t.Cleanup(func() { local = previous })
	rec, err := s.Control(t.Context(), "a", "https://wick.test"+mount, map[string]any{"action": "create", "direction": "to_browser"})
	if err != nil || rec.Transfer == nil || rec.Transfer.Request == nil {
		t.Fatal("missing instructions", err)
	}
	g := rec.Transfer
	req := g.Request
	if req.Method != "POST" || req.CLIOrigin != "https://wick.test"+mount ||
		req.Headers["X-Connector-Exchange-ID"] != rec.ID || req.Headers["X-Connector-Exchange-Action"] != "send" ||
		req.Headers["X-Connector-Exchange-Name"] == "" || req.Headers["X-Connector-Exchange-Key"] == g.Key ||
		!strings.Contains(req.CLIExample, "--transfer-key-file") || strings.Contains(req.CLIExample, g.Key) ||
		!strings.Contains(req.Body, "Raw file bytes") {
		t.Fatal("incomplete or unsafe terminal instructions")
	}
	send := func(headers map[string]string, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/public", strings.NewReader(body))
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		mounted(w, r)
		return w
	}
	if send(map[string]string{"Content-Type": "application/json"}, `{"id":"x","key":"x"}`).Code != 403 ||
		send(map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, "id=x&key=x").Code != 403 ||
		send(map[string]string{"X-Transfer-Key": g.Key}, "payload").Code != 403 {
		t.Fatal("invalid unauthenticated variants")
	}
	if send(map[string]string{"X-Connector-Exchange-Action": "send", "X-Connector-Exchange-Key": g.Key, "X-Connector-Exchange-Filename": "wrong.txt"}, "payload").Code != 404 {
		t.Fatal("missing ID")
	}
	headers := map[string]string{"X-Connector-Exchange-ID": rec.ID, "X-Connector-Exchange-Action": "send", "X-Connector-Exchange-Key": g.Key, "X-Connector-Exchange-Name": "some%20file.txt"}
	if send(headers, "raw payload").Code != 204 || send(headers, "raw payload").Code != 404 {
		t.Fatal("exact mounted upload/replay")
	}
	p, k, ok := s.find(t.Context(), rec.ID, "a", "")
	if !ok || !p.Ready || k.Name != "some file.txt" {
		t.Fatal("raw upload not ready")
	}
}
