package mcp

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/wickdocs"
)

// wickManagerStubModule mimics the real wickmanager connector (Key
// "wickmanager") with one op, so the MCP layer expands it into a
// top-level wick_manager_<op> tool without the real connector's deps.
func wickManagerStubModule() connector.Module {
	type AppListInput struct{}
	return connector.Module{
		Meta: connector.Meta{
			Key:         "wickmanager",
			Name:        "Wick Manager",
			Description: "Manage wick itself (test stub)",
			Fixed:       true,
		},
		Operations: []connector.Category{
			connector.Cat("", "",
				connector.Op("app_list", "App List", "List app config keys", AppListInput{},
					func(c *connector.Ctx) (any, error) {
						return map[string]any{"ok": true, "keys": []string{}}, nil
					}, wickdocs.Docs{}),
				connector.OpDestructive("force_swap", "Force Swap", "Force swap build", AppListInput{},
					func(c *connector.Ctx) (any, error) {
						return map[string]any{"ok": true}, nil
					}, wickdocs.Docs{}),
			),
		},
	}
}

// TestWickManagerExpandedInCatalog: wickmanager ops surface as top-level
// wick_manager_<op> tools in tools/list (so the LLM sees them directly).
func TestWickManagerExpandedInCatalog(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db, wickManagerStubModule())
	h := NewHandler(svc)

	raw := dispatchJSON(t, h, "tools/list", map[string]any{})
	if !strings.Contains(string(raw), "wick_manager_app_list") {
		t.Fatalf("tools/list must expand wickmanager ops as top-level tools:\n%s", raw)
	}
}

// TestWickManagerNotDuplicatedInMetaTools: wickmanager is surfaced ONLY as
// top-level wick_manager_* tools — it must NOT also appear as a connector in
// the wick_list discovery surface (otherwise its ops are exposed twice).
func TestWickManagerNotDuplicatedInMetaTools(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db, wickManagerStubModule())
	h := NewHandler(svc)

	raw := dispatchJSON(t, h, "tools/call", map[string]any{
		"name":      "wick_list",
		"arguments": map[string]any{},
	})
	if strings.Contains(string(raw), "Wick Manager") {
		t.Fatalf("wickmanager must not appear in wick_list (it's top-level only):\n%s", raw)
	}
}

// TestWickManagerDispatchStdio: a wick_manager_<op> call resolves over the
// stdio/JSON path (handleToolsCall) — not "unknown tool".
func TestWickManagerDispatchStdio(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db, wickManagerStubModule())
	h := NewHandler(svc)

	raw := dispatchJSON(t, h, "tools/call", map[string]any{
		"name":      "wick_manager_app_list",
		"arguments": map[string]any{},
	})
	if strings.Contains(string(raw), "unknown tool") {
		t.Fatalf("wick_manager_app_list must dispatch over stdio:\n%s", raw)
	}
	if !strings.Contains(string(raw), "\"isError\":false") {
		t.Fatalf("expected a successful op result, got:\n%s", raw)
	}
}

// TestWickManagerDispatchSSE: the same tool also resolves over the SSE
// transport (via the canonical dispatch delegation).
func TestWickManagerDispatchSSE(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db, wickManagerStubModule())
	h := NewHandler(svc)

	req := httptest.NewRequest("POST", "/mcp", nil).WithContext(localAdminCtx())
	rec := httptest.NewRecorder()
	rpcReq := rpcRequest{
		ID:     json.RawMessage("1"),
		Method: "tools/call",
		Params: json.RawMessage(`{"name":"wick_manager_app_list","arguments":{}}`),
	}

	h.handleToolsCallSSE(rec, req, rpcReq)

	body := rec.Body.String()
	if strings.Contains(body, "unknown tool") {
		t.Fatalf("wick_manager_app_list must dispatch over SSE:\n%s", body)
	}
	if !strings.Contains(body, "\"isError\":false") {
		t.Fatalf("expected a successful op result over SSE, got:\n%s", body)
	}
}

// TestWickManagerTopLevelAnnotations: top-level connector tools propagate
// op.Destructive into explicit MCP ToolAnnotation hints so read/safe ops are
// not treated as destructive by default.
func TestWickManagerTopLevelAnnotations(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db, wickManagerStubModule())
	h := NewHandler(svc)

	raw := dispatchJSON(t, h, "tools/list", map[string]any{})
	var resp struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Annotations *struct {
					ReadOnlyHint    *bool `json:"readOnlyHint"`
					DestructiveHint *bool `json:"destructiveHint"`
				} `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}

	byName := map[string]struct {
		readOnly    *bool
		destructive *bool
	}{}
	for _, tool := range resp.Result.Tools {
		if tool.Annotations != nil {
			byName[tool.Name] = struct {
				readOnly    *bool
				destructive *bool
			}{
				readOnly:    tool.Annotations.ReadOnlyHint,
				destructive: tool.Annotations.DestructiveHint,
			}
		}
	}

	safe, ok := byName["wick_manager_app_list"]
	if !ok || safe.destructive == nil || *safe.destructive {
		t.Fatalf("wick_manager_app_list must set destructiveHint=false, got %+v", safe)
	}
	if safe.readOnly == nil || !*safe.readOnly {
		t.Fatalf("wick_manager_app_list must set readOnlyHint=true, got %+v", safe)
	}

	destr, ok := byName["wick_manager_force_swap"]
	if !ok || destr.destructive == nil || !*destr.destructive {
		t.Fatalf("wick_manager_force_swap must set destructiveHint=true, got %+v", destr)
	}
	if destr.readOnly == nil || *destr.readOnly {
		t.Fatalf("wick_manager_force_swap must set readOnlyHint=false, got %+v", destr)
	}
}
