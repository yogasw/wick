package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/accesstoken"
	"github.com/yogasw/wick/internal/entity"
	plugin "github.com/yogasw/wick/internal/services/plugin"
	wp "github.com/yogasw/wick/pkg/plugin"
)

func TestServiceDelegation(t *testing.T) {
	ctx := t.Context()
	db := newTestDB(t)
	if err := db.Create(&entity.User{ID: "u", Name: "Owner", Email: "user@test.invalid"}).Error; err != nil {
		t.Fatal(err)
	}
	tokens := accesstoken.NewServiceFromDB(db)
	issued, err := tokens.Issue(ctx, "u", "test")
	if err != nil {
		t.Fatal(err)
	}
	auth := NewAuthMiddleware(tokens, approvedUsers{}, nil, "")
	ref, err := auth.resolveToken(ctx, issued.Token)
	if err != nil || ref.id != issued.Row.ID {
		t.Fatal("unbound PAT")
	}
	host := plugin.NewHost(plugin.NewTokens(""), t.TempDir())
	h := NewHandler(nil)
	h.EnableServiceTools(host, auth)
	s := h.services
	host.Add("demo", "1", wp.ServiceModule{CallbackScopes: []string{delegateScope}}, "")
	req := httptest.NewRequest("POST", "/mcp", nil)
	req = req.WithContext(context.WithValue(ctx, bindingKey{}, ref))
	if len(s.list(req)) != 0 {
		t.Fatal("stopped service listed")
	}
	tok, _ := host.Tokens.IssueCallback("demo", []string{delegateScope})
	process := host.Tokens.CallbackContext("demo")
	id := s.issue(process, "demo", ref)
	if id == "" {
		t.Fatal("grant denied")
	}
	for range 3 {
		if s.issue(process, "demo", ref) == "" {
			t.Fatal("premature quota")
		}
	}
	if s.issue(process, "demo", ref) != "" {
		t.Fatal("missing cap")
	}
	check := func(token string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/x/-/api/mcp", strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Mcp-Grant", id)
		r.Header.Set("Mcp-Action", "check")
		host.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
	check(tok, 403)
	other, _ := host.Tokens.IssueCallback("other", []string{"whoami"})
	check(other, 403)
	if !auth.recheck(ctx, ref) {
		t.Fatal("active PAT rejected")
	}
	if err := tokens.Revoke(ctx, issued.Row.ID, "u"); err != nil || auth.recheck(ctx, ref) {
		t.Fatal("revoked PAT")
	}
	if err := host.Tokens.SetCallbackRevoked("demo", true); err != nil {
		t.Fatal(err)
	}
	check(tok, 401)
	select {
	case <-process.Done():
	case <-time.After(time.Second):
		t.Fatal("grant context survived")
	}
	host.Remove("demo")
	if len(s.list(req)) != 0 {
		t.Fatal("removed service listed")
	}
}

type serviceUserResolver struct {
	approvedUsers
	user entity.User
}

func (r serviceUserResolver) GetUserByID(context.Context, string) (*entity.User, error) {
	return &r.user, nil
}

func TestServiceUserContext(t *testing.T) {
	for _, tc := range []struct {
		user entity.User
		want string
	}{
		{entity.User{ID: "owner", Approved: true}, ""},
		{entity.User{ID: "owner"}, "insufficient_scope"},
		{entity.User{ID: "other", Approved: true}, "invalid_token"},
	} {
		auth := NewAuthMiddleware(nil, serviceUserResolver{user: tc.user}, nil, "")
		ctx, rejection := auth.userContext(t.Context(), "owner")
		if rejection != tc.want {
			t.Fatalf("got %q, want %q", rejection, tc.want)
		}
		if ctx.Value(bindingKey{}) != nil {
			t.Fatal("loading a user must not grant ticket issuance")
		}
	}
}
