package agents

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/pkg/tool"
)

type fakeAgentScope struct{}

func (fakeAgentScope) AllowConnector(string) bool        { return true }
func (fakeAgentScope) AllowAccount(string, string) bool  { return true }
func (fakeAgentScope) AllowOp(string, string, bool) bool { return true }

func adminAccessCtx(u *entity.User, agent bool) (*httptest.ResponseRecorder, *tool.Ctx) {
	r := httptest.NewRequest(http.MethodPatch, "/tools/agents/api/team/agents/x", nil)
	ctx := context.Background()
	if u != nil {
		ctx = login.WithUser(ctx, u, nil)
	}
	if agent {
		ctx = connectors.WithAgentScope(ctx, fakeAgentScope{})
	}
	r = r.WithContext(ctx)
	w := httptest.NewRecorder()
	return w, tool.NewCtx(w, r, nil, tool.Tool{Key: "agents", Path: "/tools/agents"}, nil, nil)
}

func TestValidAdminAccess(t *testing.T) {
	admin := &entity.User{ID: "a", Role: entity.RoleAdmin, Approved: true}
	plain := &entity.User{ID: "p", Role: entity.RoleUser, Approved: true}
	str := func(s string) *string { return &s }

	t.Run("absent keeps stored", func(t *testing.T) {
		_, c := adminAccessCtx(plain, false)
		got, ok := validAdminAccess(c, nil, "full_host")
		if !ok || got != team.AdminAccessFullHost {
			t.Fatalf("got %q %v", got, ok)
		}
	})
	t.Run("admin sets level", func(t *testing.T) {
		_, c := adminAccessCtx(admin, false)
		got, ok := validAdminAccess(c, str("full_host"), "off")
		if !ok || got != team.AdminAccessFullHost {
			t.Fatalf("got %q %v", got, ok)
		}
	})
	t.Run("unknown level is 400", func(t *testing.T) {
		w, c := adminAccessCtx(admin, false)
		if _, ok := validAdminAccess(c, str("root"), "off"); ok || w.Code != http.StatusBadRequest {
			t.Fatalf("ok=%v code=%d", ok, w.Code)
		}
	})
	t.Run("non-admin is 403", func(t *testing.T) {
		w, c := adminAccessCtx(plain, false)
		if _, ok := validAdminAccess(c, str("admin"), "off"); ok || w.Code != http.StatusForbidden {
			t.Fatalf("ok=%v code=%d", ok, w.Code)
		}
	})
	t.Run("agent session is 403 even for an admin", func(t *testing.T) {
		w, c := adminAccessCtx(admin, true)
		if _, ok := validAdminAccess(c, str("full_host"), "off"); ok || w.Code != http.StatusForbidden {
			t.Fatalf("ok=%v code=%d", ok, w.Code)
		}
	})
	t.Run("unchanged value needs no admin", func(t *testing.T) {
		_, c := adminAccessCtx(plain, false)
		got, ok := validAdminAccess(c, str("admin"), "admin")
		if !ok || got != team.AdminAccessAdmin {
			t.Fatalf("got %q %v", got, ok)
		}
	})
}
