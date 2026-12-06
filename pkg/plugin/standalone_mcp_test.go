package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/wickdocs"
)

func TestStandaloneMCPFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		ok   bool
	}{
		{"stdio", []string{"--stdio"}, true},
		{"http", []string{"--port=8080", "--auth"}, true},
		{"missing auth", []string{"--port", "8080"}, false},
		{"out of range", []string{"--port", "65536", "--auth"}, false},
		{"both modes", []string{"--stdio", "--port", "0"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseMCPOptions(tc.args); (err == nil) != tc.ok {
				t.Fatalf("parse options: %v", err)
			}
		})
	}
	for _, args := range [][]string{nil, {"--dump-manifest"}, {"--run-op", "lookup"}} {
		if isStandaloneMCP(args) {
			t.Fatalf("traditional mode intercepted: %v", args)
		}
	}
}

func TestStandaloneMCPTools(t *testing.T) {
	type input struct {
		Count int `wick:"required"`
	}
	lookup := connector.Op("lookup", "Lookup", "Run a lookup", input{}, func(c *connector.Ctx) (any, error) {
		return map[string]any{"count": c.InputInt("count"), "secret": c.Cfg("token")}, nil
	}, wickdocs.Docs{})
	write := lookup
	write.Key, write.Destructive = "write", true
	config := lookup
	config.Key, config.ConfigOnly = "picker", true
	hidden := lookup
	hidden.Key, hidden.VisibleWhen = "hidden", "mode:enabled"
	mod := connector.Module{
		Meta:       connector.Meta{Key: "test_connector"},
		Configs:    []entity.Config{{Key: "mode", Value: "disabled"}, {Key: "token", IsSecret: true}},
		Operations: []connector.Category{connector.Cat("Tools", "", lookup, write, config, hidden)},
	}
	cfg := connector.EffectiveConfigValues(mod, map[string]string{"token": "private-test-token"})
	if _, err := standaloneServer(mod, cfg, map[string]bool{"missing": true}); err == nil {
		t.Fatal("unknown opt-in accepted")
	}
	for _, tc := range []struct {
		allowed    map[string]bool
		fullAccess bool
		blocked    []string
		allowWrite bool
	}{
		{},
		{allowed: map[string]bool{"write": true}, allowWrite: true},
		{fullAccess: true, allowWrite: true},
		{allowed: map[string]bool{"write": true}, fullAccess: true, blocked: []string{"write"}},
	} {
		server, err := standaloneServerWithPolicy(mod, cfg, tc.allowed, tc.fullAccess, tc.blocked)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		st, ct := mcp.NewInMemoryTransports()
		ss, err := server.Connect(ctx, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ss.Close() })
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		list, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, tool := range list.Tools {
			names[tool.Name] = true
		}
		if !names["lookup"] || names["write"] != tc.allowWrite || names["picker"] || names["hidden"] {
			t.Fatalf("unexpected tools: %v", names)
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "lookup", Arguments: map[string]int{"count": 7}})
		if err != nil || result.IsError {
			t.Fatalf("call returned %v, %v", result, err)
		}
		got := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(got, `"count":7`) || !strings.Contains(got, "[masked]") || strings.Contains(got, cfg["token"]) {
			t.Fatalf("unexpected result: %s", got)
		}
	}
}

func TestStandaloneConfig(t *testing.T) {
	mod := connector.Module{Configs: []entity.Config{{Key: "mode", Value: "default"}, {Key: "url", Required: true}}}
	if _, err := standaloneConfig(mod, ""); err == nil {
		t.Fatal("missing required config accepted")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"url":"https://example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := standaloneConfig(mod, path)
	if err != nil || got["mode"] != "default" || got["url"] != "https://example.com" {
		t.Fatalf("config = %v, err = %v", got, err)
	}
}

func TestStandaloneMCPHTTPAuth(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	handler := standaloneHTTPHandler(server, "secret")
	for _, tc := range []struct {
		token  string
		status int
	}{
		{"", http.StatusUnauthorized},
		{"Bearer wrong", http.StatusUnauthorized},
		{"Bearer secret", http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequest(http.MethodPut, "http://localhost/mcp", nil)
		if tc.token != "" {
			req.Header.Set("Authorization", tc.token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("status = %d, want %d", res.Code, tc.status)
		}
	}
}

func TestStandaloneMCPNegotiatesStatelessAndLegacy(t *testing.T) {
	doctor := connector.Op("doctor", "Doctor", "Check connector status", struct{}{}, func(*connector.Ctx) (any, error) {
		return "diagnosis-ok", nil
	}, wickdocs.Docs{})
	mod := connector.Module{
		Meta:       connector.Meta{Key: "test_connector"},
		Operations: []connector.Category{connector.Cat("Diagnostics", "", doctor)},
	}
	server, err := standaloneServer(mod, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := standaloneHTTPHandler(server, "test-token")
	post := func(body, version, method, session string, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		if authenticated {
			r.Header.Set("Authorization", "Bearer test-token")
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if version != "" {
			r.Header.Set("MCP-Protocol-Version", version)
		}
		if method != "" {
			r.Header.Set("Mcp-Method", method)
		}
		if method == "tools/call" {
			r.Header.Set("Mcp-Name", "doctor")
		}
		if session != "" {
			r.Header.Set("Mcp-Session-Id", session)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	checkTools := func(w *httptest.ResponseRecorder) {
		t.Helper()
		var rs struct {
			Result mcp.ListToolsResult `json:"result"`
		}
		err := json.Unmarshal(w.Body.Bytes(), &rs)
		if w.Code != http.StatusOK || err != nil || len(rs.Result.Tools) != 1 || rs.Result.Tools[0].Name != "doctor" {
			t.Fatalf("tools/list: HTTP %d %s (%v)", w.Code, w.Body.String(), err)
		}
	}
	const current = "2026-07-28"
	const meta = `{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	discover := post(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":`+meta+`}}`, current, "server/discover", "", true)
	var discovery struct {
		Result mcp.DiscoverResult `json:"result"`
	}
	if err := json.Unmarshal(discover.Body.Bytes(), &discovery); discover.Code != http.StatusOK || err != nil ||
		!slices.Contains(discovery.Result.SupportedVersions, current) || discover.Header().Get("Mcp-Session-Id") != "" {
		t.Fatalf("stateless discovery: HTTP %d %s (%v)", discover.Code, discover.Body.String(), err)
	}
	listBody := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":` + meta + `}}`
	if unauthorized := post(listBody, current, "tools/list", "", false); unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated tools/list: HTTP %d", unauthorized.Code)
	}
	checkTools(post(listBody, current, "tools/list", "", true))
	call := post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"doctor","arguments":{},"_meta":`+meta+`}}`, current, "tools/call", "", true)
	if call.Code != http.StatusOK || !strings.Contains(call.Body.String(), "diagnosis-ok") {
		t.Fatalf("stateless tools/call: HTTP %d %s", call.Code, call.Body.String())
	}

	const legacy = "2025-11-25"
	init := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"test","version":"1"},"capabilities":{}}}`, "", "", "", true)
	session := init.Header().Get("Mcp-Session-Id")
	if init.Code != http.StatusOK || session == "" {
		t.Fatalf("legacy initialization: HTTP %d %s, session %q", init.Code, init.Body.String(), session)
	}
	ready := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, legacy, "", session, true)
	if ready.Code != http.StatusAccepted {
		t.Fatalf("legacy initialized: HTTP %d %s", ready.Code, ready.Body.String())
	}
	checkTools(post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, legacy, "", session, true))
}
