package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
)

func TestBrowserAuthorizationUsesProtectedRoute(t *testing.T) {
	svc := NewService(newGrantTestRepo(t), "https://wick.example")
	callback := "https://client.example/callback"
	client, err := svc.RegisterClient(context.Background(), RegisterClientParams{
		ClientName:   "Fixture",
		RedirectURIs: []string{callback},
	})
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	digest := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {client.ClientID},
		"redirect_uri":          {callback},
		"state":                 {"state+with space"},
		"response_type":         {"code"},
		"scope":                 {"mcp"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(digest[:])},
		"code_challenge_method": {"S256"},
	}
	mux := http.NewServeMux()
	NewHandler(svc, nil).Register(mux, nil)
	target := browserAuthorizePath + "?" + q.Encode()

	// Old discovery URLs remain usable, but the only consent surface is
	// the protected browser path, including for forms from an old page.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/oauth/authorize?"+q.Encode(), nil))
		if w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != target {
			t.Fatalf("legacy %s redirect: %d %s", method, w.Code, w.Header().Get("Location"))
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("authorization redirect can be cached")
		}
	}

	// Missing session: login must resume the exact protected URL.
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/auth/login" {
		t.Fatalf("login redirect: %d %s", w.Code, w.Header().Get("Location"))
	}
	found := false
	for _, c := range w.Result().Cookies() {
		if c.Value == target && c.HttpOnly {
			found = true
		}
	}
	if !found {
		t.Fatal("protected authorization URL was not preserved")
	}

	// With a resolved browser session, require explicit consent on that path.
	user := &entity.User{Email: "fixture@example.com", Approved: true}
	if err := svc.repo.db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	withUser := func(req *http.Request) *http.Request {
		return req.WithContext(login.WithUser(req.Context(), user, nil))
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, withUser(httptest.NewRequest(http.MethodGet, target, nil)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `action="/auth/oauth/authorize"`) {
		t.Fatalf("consent must post through the protected browser route (status %d)", w.Code)
	}

	// The client gets its original state and an actual code, not a dashboard.
	q.Set("decision", "approve")
	req := httptest.NewRequest(http.MethodPost, browserAuthorizePath, strings.NewReader(q.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, withUser(req))
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusFound || loc.Host != "client.example" ||
		loc.Path != "/callback" || loc.Query().Get("state") != q.Get("state") || loc.Query().Get("code") == "" {
		t.Fatalf("expected OAuth callback with code and state, status=%d", w.Code)
	}

	// If the session expires while the form is open, require login and a new
	// consent decision instead of forwarding the old approval.
	req = httptest.NewRequest(http.MethodPost, browserAuthorizePath, strings.NewReader(q.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/auth/login" {
		t.Fatalf("expired consent: %d %s", w.Code, w.Header().Get("Location"))
	}
	for _, c := range w.Result().Cookies() {
		if c.Value == target {
			return
		}
	}
	t.Fatal("expired consent did not retain the original authorization request")
}
