package plugin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStandaloneTunnelHost(t *testing.T) {
	const token = "test-token"
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	tests := []struct {
		name      string
		publicURL string
		host      string
		token     string
		want      int
	}{
		{"configured tunnel", "https://cad.example.test/mcp", "cad.example.test", token, http.StatusOK},
		{"different host", "https://cad.example.test/mcp", "other.example.test", token, http.StatusForbidden},
		{"different port", "https://cad.example.test:8443/mcp", "cad.example.test:9443", token, http.StatusForbidden},
		{"no tunnel configured", "", "cad.example.test", token, http.StatusForbidden},
		{"loopback", "", "localhost", token, http.StatusOK},
		{"missing token", "https://cad.example.test/mcp", "cad.example.test", "", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mcpServer := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			handler := standaloneTunnelHost(standaloneStreamableHandler(mcpServer), tt.publicURL)
			server := httptest.NewServer(standaloneHeaderAuth(handler, token, "/mcp", "Authorization"))
			defer server.Close()

			req, err := http.NewRequest(http.MethodPost, server.URL+"/mcp", strings.NewReader(initialize))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tt.host
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != tt.want {
				t.Fatalf("status = %d, want %d", res.StatusCode, tt.want)
			}
		})
	}
}
