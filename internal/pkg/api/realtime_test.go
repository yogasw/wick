package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yogasw/wick/internal/mcp"
	serviceplugin "github.com/yogasw/wick/internal/services/plugin"
)

func TestRealtimeRequiresServiceIdentityAndScope(t *testing.T) {
	tokens := serviceplugin.NewTokens("")
	host := serviceplugin.NewHost(tokens, t.TempDir())
	registerRealtime(host, mcp.NewHandler(nil), nil)
	for _, tc := range []struct {
		key, scope string
		want       int
	}{
		{"other", "mcp.realtime", 403},
		{"realtime", "whoami", 403},
		{"realtime", "mcp.realtime", 403}, // plugin is not installed
	} {
		token, ok := tokens.IssueCallback(tc.key, []string{tc.scope})
		if !ok {
			t.Fatal("callback issuance")
		}
		req := httptest.NewRequest(http.MethodPost, "/x/-/api/realtime", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		host.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("got %d for %s %s", w.Code, tc.key, tc.scope)
		}
	}
}
