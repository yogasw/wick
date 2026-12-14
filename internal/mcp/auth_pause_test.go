package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/accesstoken"
	"github.com/yogasw/wick/internal/entity"
)

func TestPausedPATResponseProvidesResumeGuidanceOnlyForRecognizedToken(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	owner := entity.User{ID: "profile-owner", Name: "Private Owner", Email: "owner@example.test"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	tokens := accesstoken.NewServiceFromDB(db)
	issued, err := tokens.Issue(ctx, owner.ID, "private token label")
	if err != nil {
		t.Fatal(err)
	}
	if err := tokens.SetPaused(ctx, issued.Row.ID, owner.ID, true); err != nil {
		t.Fatal(err)
	}

	auth := NewAuthMiddleware(tokens, approvedUsers{}, nil, "")
	h := auth.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	call := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := call(issued.Token)
	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || rec.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(body, "credential_paused") || !strings.Contains(body, "/profile/tokens") ||
		!strings.Contains(body, "select Resume") {
		t.Fatalf("paused response: %d %s", rec.Code, body)
	}
	for _, secret := range []string{issued.Token, issued.Row.ID, issued.Row.Name, owner.ID, owner.Email} {
		if strings.Contains(body, secret) {
			t.Fatalf("paused response revealed a credential or account detail")
		}
	}
	rec = call(accesstoken.Prefix + strings.Repeat("0", 32))
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "Resume") {
		t.Fatalf("invalid token response: %d %s", rec.Code, rec.Body.String())
	}
	if err := tokens.SetPaused(ctx, issued.Row.ID, owner.ID, false); err != nil {
		t.Fatal(err)
	}
	if rec := call(issued.Token); rec.Code != http.StatusOK {
		t.Fatalf("retry after Resume: %d %s", rec.Code, rec.Body.String())
	}
}
