package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestParseOptions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		valid bool
	}{
		{"stdio", []string{"--stdio"}, true},
		{"authenticated HTTP", []string{"--port", "8080", "--auth"}, true},
		{"missing auth", []string{"--port", "8080"}, false},
		{"mixed transports", []string{"--stdio", "--port", "8080", "--auth"}, false},
		{"invalid port", []string{"--port", "65536", "--auth"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseOptions(tc.args); (err == nil) != tc.valid {
				t.Fatalf("parse %v: %v", tc.args, err)
			}
		})
	}
}

func TestProxyTools(t *testing.T) {
	ctx := context.Background()
	upstream := mcp.NewServer(&mcp.Implementation{Name: "fake-freecad", Version: "1"}, nil)
	type input struct {
		Document string `json:"document"`
	}
	mcp.AddTool(upstream, &mcp.Tool{Name: "open_document"}, func(_ context.Context, _ *mcp.CallToolRequest, args input) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: args.Document}}}, nil, nil
	})
	backend := connectMemory(t, upstream)
	client := connectMemory(t, proxyServer(backend))
	tools, err := client.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "open_document" {
		t.Fatalf("tools = %#v, error = %v", tools, err)
	}
	result, err := client.CallTool(ctx, &mcp.CallToolParams{
		Name: "open_document", Arguments: input{Document: "part.FCStd"},
	})
	if err != nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("tool result = %#v, error = %v", result, err)
	}
	if text, ok := result.Content[0].(*mcp.TextContent); !ok || text.Text != "part.FCStd" {
		t.Fatalf("content = %#v", result.Content)
	}
}

func connectMemory(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestHTTPAuthentication(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	handler := httpHandler(server, "secret")
	for _, tc := range []struct {
		header string
		status int
	}{
		{"", http.StatusUnauthorized},
		{"Bearer incorrect", http.StatusUnauthorized},
		// A valid token reaches the MCP handler, which rejects this HTTP verb.
		{"Bearer secret", http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequest(http.MethodPut, "http://localhost/mcp", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Errorf("HTTP status = %d, want %d: %s", res.Code, tc.status, res.Body.String())
		}
	}
}
