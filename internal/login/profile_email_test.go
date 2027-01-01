package login

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"github.com/golang-jwt/jwt/v5"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/sso"
	"golang.org/x/crypto/bcrypt"
)

func TestProfileEmailChange(t *testing.T) {
	ctx := context.Background()
	db := newLoginSQLite(t)
	svc := NewService(db, "reserved@example.com")
	hash, err := bcrypt.GenerateFromPassword([]byte("current-secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	u := &entity.User{Email: "old@example.com", Name: "Member", Approved: true, Role: entity.RoleUser, PasswordHash: string(hash)}
	other := &entity.User{Email: "taken@example.com", Name: "Other", Approved: true}
	for _, account := range []*entity.User{u, other} {
		if err := db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{svc: svc, cfg: policyConfig{}}
	post := func(email, password string, user *entity.User, headers map[string]string) *httptest.ResponseRecorder {
		values := url.Values{"email": {email}, "current_password": {password}, "user_id": {other.ID}}
		r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/profile/email", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		if user != nil {
			r = r.WithContext(WithUser(r.Context(), user, nil))
		}
		w := httptest.NewRecorder()
		h.changeProfileEmail(w, r)
		return w
	}
	assertUnchanged := func() {
		t.Helper()
		got, err := svc.GetUserByID(ctx, u.ID)
		if err != nil || got.Email != u.Email || got.Role != u.Role || got.PasswordHash != u.PasswordHash || !got.Approved {
			t.Fatalf("account changed after rejected request: %v", err)
		}
	}
	for _, tc := range []struct{ email, password, message string }{
		{"bad address", "current-secret", "Enter a valid email"},
		{"new@example.com", "wrong", "Current Wick password is incorrect"},
		{"taken@example.com", "current-secret", "already in use"},
		{"reserved@example.com", "current-secret", "reserved for an administrator"},
		{"old@example.com", "current-secret", "Enter a different email"},
	} {
		w := post(tc.email, tc.password, u, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.message) {
			t.Fatalf("expected %q, got status %d", tc.message, w.Code)
		}
		assertUnchanged()
	}
	for _, tc := range []struct {
		user    *entity.User
		headers map[string]string
	}{
		{nil, nil},
		{u, map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{u, map[string]string{"Cookie": impersonatorCookieName + "=session"}},
	} {
		if w := post("new@example.com", "current-secret", tc.user, tc.headers); w.Code != http.StatusForbidden {
			t.Fatalf("wanted forbidden, got %d", w.Code)
		}
		assertUnchanged()
	}

	// SSO-enabled installations may not use a password alone or a forged
	// email header to claim a new federated email.
	ssoSvc := sso.NewService(db)
	if err := ssoSvc.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ssoSvc.Update(ctx, entity.SSOProviderCloudflare, sso.UpdateInput{
		Enabled: true, CloudflareTeamDomain: "https://team.cloudflareaccess.com",
		CloudflareAudience: strings.Repeat("a", 64),
	}); err != nil {
		t.Fatal(err)
	}
	h.sso = ssoSvc
	w := post("new@example.com", "current-secret", u, map[string]string{"Cf-Access-Authenticated-User-Email": "new@example.com"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "verified Cloudflare Access identity") {
		t.Fatalf("unverified Cloudflare email not rejected: %d", w.Code)
	}
	assertUnchanged()
	h.sso = nil
	h.cfg = policyConfig{mandatory: true}
	w = post("new@example.com", "current-secret", u, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "verified new SSO identity") {
		t.Fatalf("mandatory SSO allowed unverified email: %d", w.Code)
	}
	assertUnchanged()
	h.cfg = policyConfig{}

	w = post("  New@Example.COM  ", "current-secret", u, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/profile?email=1" {
		t.Fatalf("email change failed: status %d", w.Code)
	}
	got, err := svc.LoginWithPassword(ctx, "new@example.com", "current-secret")
	if err != nil || got.ID != u.ID || got.Name != u.Name || got.Role != u.Role || got.IsOwner != u.IsOwner || !got.Approved || got.PasswordHash != u.PasswordHash {
		t.Fatalf("identity/privileges not preserved: %v", err)
	}
	if _, err := svc.LoginWithPassword(ctx, u.Email, "current-secret"); err == nil {
		t.Fatal("old email still works")
	}
	if account, err := svc.GetUserByID(ctx, other.ID); err != nil || account.Email != other.Email {
		t.Fatal("changed another account")
	}
}

type profileEmailTransport func(*http.Request) (*http.Response, error)

func (f profileEmailTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProfileEmailVerifiedCloudflare(t *testing.T) {
	ctx := context.Background()
	db := newLoginSQLite(t)
	svc := NewService(db, "")
	hash, err := bcrypt.GenerateFromPassword([]byte("current-secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	u := &entity.User{Email: "old@example.com", Name: "Member", Approved: true, Role: entity.RoleAdmin, PasswordHash: string(hash)}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	ssoSvc := sso.NewService(db)
	if err := ssoSvc.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	issuer := "https://team.cloudflareaccess.com"
	aud := strings.Repeat("a", 64)
	if err := ssoSvc.Update(ctx, entity.SSOProviderCloudflare, sso.UpdateInput{
		Enabled: true, CloudflareTeamDomain: issuer, CloudflareAudience: aud, AllowedDomains: "example.com",
	}); err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// Stub the configured team's public JWKS endpoint. No external network
	// or real Cloudflare credentials are used by this integration test.
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	http.DefaultTransport = profileEmailTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != issuer+"/cdn-cgi/access/certs" {
			return nil, fmt.Errorf("unexpected JWKS URL %s", r.URL)
		}
		body := fmt.Sprintf(`{"keys":[{"kid":"test-key","kty":"RSA","alg":"RS256","n":"%s","e":"%s"}]}`,
			base64.RawURLEncoding.EncodeToString(key.N.Bytes()), base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()))
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	sign := func(email string) string {
		t.Helper()
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": issuer, "aud": aud, "exp": time.Now().Add(time.Minute).Unix(), "sub": "test-user",
			"email": email, "type": "app",
		})
		token.Header["kid"] = "test-key"
		raw, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	h := &Handler{svc: svc, sso: ssoSvc, cfg: policyConfig{}}
	post := func(email, assertion string) *httptest.ResponseRecorder {
		v := url.Values{"email": {email}, "current_password": {"current-secret"}}
		r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/profile/email", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
		r = r.WithContext(WithUser(r.Context(), u, nil))
		w := httptest.NewRecorder()
		h.changeProfileEmail(w, r)
		return w
	}
	for _, bad := range []struct{ email, assertion string }{
		{"new@example.com", sign("different@example.com")},
		{"new@other.example", sign("new@other.example")},
		{"new@example.com", "forged.token.value"},
	} {
		if w := post(bad.email, bad.assertion); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "verified Cloudflare Access identity") {
			t.Fatalf("rejected assertion returned status %d", w.Code)
		}
	}
	if got, err := svc.GetUserByID(ctx, u.ID); err != nil || got.Email != u.Email {
		t.Fatal("unverified change saved")
	}
	if w := post("new@example.com", sign("new@example.com")); w.Code != http.StatusSeeOther {
		t.Fatalf("verified change failed with status %d", w.Code)
	}
	got, err := svc.GetUserByID(ctx, u.ID)
	if err != nil || got.Email != "new@example.com" || !got.Approved || got.Role != u.Role || got.PasswordHash != u.PasswordHash {
		t.Fatalf("verified email update did not preserve account: %v", err)
	}
}
