package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStandaloneTailRedactsRequest(t *testing.T) {
	var out strings.Builder
	activity := &mcpActivity{out: &out}
	activity.menu([]string{"logs", "tail"})
	request := httptest.NewRequest(http.MethodGet, "/unexpected?code=query-secret", strings.NewReader("body-secret"))
	request.Header.Set("User-Agent", "client-example")
	request.Header.Set("Authorization", "Bearer bearer-secret")
	request.Header.Set("Cookie", "cookie-secret")
	endpoint := &mcpEndpoint{route: "/mcp", handler: http.NotFoundHandler()}
	activity.serve(endpoint, httptest.NewRecorder(), request)

	for _, expected := range []string{`#1 GET "/unexpected"`, `ua="client-example"`, "auth=present (redacted)", "#1 GET → 404"} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("missing %q in %s", expected, out.String())
		}
	}
	if strings.Contains(out.String(), "-secret") {
		t.Fatal("tail exposed a credential, query, or body")
	}
}

func TestStandaloneActivityReportsToolCatalogSize(t *testing.T) {
	a := &mcpActivity{}
	handler := a.receiving(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "example"}}}, nil
	})
	_, _ = handler(t.Context(), "tools/list", nil)
	if len(a.recent) != 1 || !strings.Contains(a.recent[0], "MCP tools/list → ok (1 tools)") {
		t.Fatalf("unexpected activity: %v", a.recent)
	}
}
