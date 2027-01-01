package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
)

// executeOffScope switches wick_execute off, as an agent whose feature
// for it is disabled.
type executeOffScope struct{ openScope }

func (executeOffScope) AllowKey(string) bool { return true }
func (executeOffScope) AllowTool(name string) bool {
	return name != "wick_execute"
}

// TestSSEWickExecuteHonoursToolAllowed: asking for an event stream must
// not bypass the per-agent tool switch that the JSON path enforces, for a
// single call and for a batch.
func TestSSEWickExecuteHonoursToolAllowed(t *testing.T) {
	h := NewHandler(nil)
	ctx := login.WithUser(context.Background(), &entity.User{ID: "u1", Role: entity.RoleUser, Approved: true}, nil)
	ctx = connectors.WithAgentScope(ctx, executeOffScope{})

	for name, args := range map[string]string{
		"single": `{"tool_id":"conn:abc/op"}`,
		"batch":  `{"calls":[{"tool_id":"conn:abc/op","params":{}}]}`,
	} {
		params, _ := json.Marshal(map[string]any{"name": "wick_execute", "arguments": json.RawMessage(args)})
		req := httptest.NewRequest("POST", "/mcp", nil).WithContext(ctx)
		req.Header.Set("Accept", "text/event-stream")
		w := newFlushRecorder()
		h.handleToolsCallSSE(w, req, rpcRequest{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "tools/call", Params: params})
		if body := w.Body.String(); !strings.Contains(body, "switched off") {
			t.Fatalf("%s: SSE wick_execute ran with the tool switched off:\n%s", name, body)
		}
	}
}
