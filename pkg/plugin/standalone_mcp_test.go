package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	for _, allowWrite := range []bool{false, true} {
		var allowed map[string]bool
		if allowWrite {
			allowed = map[string]bool{"write": true}
		}
		server, err := standaloneServer(mod, cfg, allowed)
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
		if !names["lookup"] || names["write"] != allowWrite || names["picker"] || names["hidden"] {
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
