package login

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/sso"
)

type policyConfig struct {
	mandatory bool
	passkey   bool
}

func (c policyConfig) SSORequired() bool                         { return c.mandatory }
func (c policyConfig) PasskeyEnabled() bool                      { return c.passkey }
func (c policyConfig) AppURL() string                            { return "https://wick.example.com" }
func (c policyConfig) Set(context.Context, string, string) error { return nil }
func (c policyConfig) SessionSecret() string                     { return "test-secret" }
func (c policyConfig) AdminPasswordChanged() bool                { return true }

func TestMandatorySSORejectsDirectLoginAndOldSessions(t *testing.T) {
	cfg := policyConfig{mandatory: true, passkey: true}
	h := &Handler{cfg: cfg}
	req := httptest.NewRequest(http.MethodPost, "https://wick.example.com/auth/login-password", nil)
	w := httptest.NewRecorder()
	h.loginPassword(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("password status %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.beginPasskeyLogin(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("passkey status %d", w.Code)
	}
	m := NewMiddleware(nil, cfg)
	if m.sessionAllowed(req, sessionAuth{}) {
		t.Fatal("accepted old session")
	}
	if !m.sessionAllowed(req, sessionAuth{Method: "sso"}) {
		t.Fatal("rejected SSO session")
	}
}

func TestCloudflareSessionRequiresOriginalAssertion(t *testing.T) {
	cfg := policyConfig{}
	m := NewMiddleware(nil, cfg)
	auth := sessionAuth{Method: "cloudflare", AssertionHash: assertionHash("verified-token"), AssertionExpiry: time.Now().Add(time.Minute).Unix()}
	encoded, err := encryptSession(cfg.SessionSecret(), "user", nil, time.Minute, auth)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := decryptSessionPayload(cfg.SessionSecret(), encoded)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "https://wick.example.com", nil)
	if m.sessionAllowed(req, payload.Auth) {
		t.Fatal("cookie alone accepted")
	}
	req.Header.Set("Cf-Access-Jwt-Assertion", "other")
	if m.sessionAllowed(req, payload.Auth) {
		t.Fatal("different assertion accepted")
	}
	req.Header.Set("Cf-Access-Jwt-Assertion", "verified-token")
	if !m.sessionAllowed(req, payload.Auth) {
		t.Fatal("valid assertion rejected")
	}
	payload.Auth.AssertionExpiry = time.Now().Add(-time.Minute).Unix()
	if m.sessionAllowed(req, payload.Auth) {
		t.Fatal("expired assertion accepted")
	}
}

func TestCloudflareRequiresExistingApprovedAccount(t *testing.T) {
	ctx := context.Background()
	svc := NewService(newLoginSQLite(t), "owner@example.com")
	owner, err := svc.UpsertUser(ctx, "owner@example.com", "Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := svc.UpsertUser(ctx, "pending@example.com", "Pending", "")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{svc: svc}
	if _, err := h.approvedCloudflareUser(ctx, "missing@example.com"); err == nil {
		t.Fatal("unknown account allowed")
	}
	if _, err := h.approvedCloudflareUser(ctx, pending.Email); err == nil {
		t.Fatal("pending account allowed")
	}
	u, err := h.approvedCloudflareUser(ctx, owner.Email)
	if err != nil || u.ID != owner.ID || u.IsAdmin() != owner.IsAdmin() {
		t.Fatal("existing approved account changed")
	}
	if _, err := svc.GetUserByEmail(ctx, "missing@example.com"); err == nil {
		t.Fatal("unexpected auto-registration")
	}
}

func TestPasskeyCeremonySingleUseAndExpiry(t *testing.T) {
	db := newLoginSQLite(t)
	if err := db.AutoMigrate(&entity.Passkey{}, &entity.PasskeyCeremony{}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{svc: NewService(db, ""), cfg: policyConfig{passkey: true}}
	req := httptest.NewRequest("POST", "https://wick.example.com/auth/passkey/begin", nil)
	w := httptest.NewRecorder()
	h.saveCeremony(w, req, "login", "", &webauthn.SessionData{Challenge: "challenge"}, map[string]any{})
	if w.Code != 200 {
		t.Fatalf("begin=%d: %s", w.Code, w.Body.String())
	}
	finish := httptest.NewRequest("POST", "https://wick.example.com/auth/passkey/finish", nil)
	for _, c := range w.Result().Cookies() {
		finish.AddCookie(c)
	}
	if _, err := h.consumeCeremony(httptest.NewRecorder(), finish, "register", ""); err == nil {
		t.Fatal("wrong purpose accepted")
	}
	if data, err := h.consumeCeremony(httptest.NewRecorder(), finish, "login", ""); err != nil || data.Challenge != "challenge" {
		t.Fatalf("consume %v", err)
	}
	if _, err := h.consumeCeremony(httptest.NewRecorder(), finish, "login", ""); err == nil {
		t.Fatal("challenge replay accepted")
	}
	if _, err := passkeyRP("http://wick.example.com"); err == nil {
		t.Fatal("insecure origin accepted")
	}
	if _, err := passkeyRP("https://wick.example.com"); err != nil {
		t.Fatal(err)
	}
}

func TestCloudflareLogoutClearsWickAndRedirects(t *testing.T) {
	cfg := policyConfig{}
	h := &Handler{cfg: cfg, midd: NewMiddleware(nil, cfg)}
	req := httptest.NewRequest("POST", "https://wick.example.com/auth/logout", nil)
	req.Header.Set("Cf-Access-Jwt-Assertion", "access-token")
	w := httptest.NewRecorder()
	h.logout(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/cdn-cgi/access/logout" {
		t.Fatalf("logout response %d %s", w.Code, w.Header().Get("Location"))
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName() && c.MaxAge < 0 {
			return
		}
	}
	t.Fatal("Wick session cookie was not cleared")
}

func TestCloudflareDeniedLoginChoice(t *testing.T) {
	db := newLoginSQLite(t)
	providers := sso.NewService(db)
	if err := providers.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := providers.Update(context.Background(), entity.SSOProviderCloudflare, sso.UpdateInput{
		Enabled: true, CloudflareTeamDomain: "https://team.cloudflareaccess.com",
		CloudflareAudience: strings.Repeat("a", 64),
	}); err != nil {
		t.Fatal(err)
	}
	for _, mandatory := range []bool{false, true} {
		h := &Handler{cfg: policyConfig{mandatory: mandatory, passkey: true}, sso: providers}
		req := httptest.NewRequest("GET", "https://wick.example.com/auth/login", nil)
		w := httptest.NewRecorder()
		h.cloudflareDenied(w, req, "person@example.com")
		body := w.Body.String()
		if w.Code != http.StatusForbidden || !strings.Contains(body, "person@example.com") {
			t.Fatal("missing verified identity or denial status")
		}
		if strings.Contains(body, "/auth/login?method=choose") == mandatory {
			t.Fatal("incorrect local login choice for mandatory policy")
		}
		req = httptest.NewRequest("GET", "https://wick.example.com/auth/login?method=choose", nil)
		// The explicit method selector must render the login page, without
		// retrying Cloudflare's assertion, even when a header is present.
		req.Header.Set("Cf-Access-Jwt-Assertion", "not-a-valid-assertion")
		w = httptest.NewRecorder()
		h.loginPage(w, req)
		body = w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("method choice returned %d", w.Code)
		}
		if strings.Contains(body, "/auth/login-password") == mandatory || strings.Contains(body, "id=\"passkey-login\"") == mandatory {
			t.Fatal("login methods did not respect policy")
		}
	}
	if err := providers.Update(context.Background(), entity.SSOProviderGoogle, sso.UpdateInput{
		Enabled: true, ClientID: "client", ClientSecret: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{cfg: policyConfig{mandatory: true}, sso: providers}
	w := httptest.NewRecorder()
	h.cloudflareDenied(w, httptest.NewRequest("GET", "/auth/login", nil), "person@example.com")
	if !strings.Contains(w.Body.String(), "Choose another SSO provider") {
		t.Fatal("mandatory SSO should still allow another configured provider")
	}

}

func TestCloudflareSessionMismatchKeepsCookie(t *testing.T) {
	cfg := policyConfig{}
	m := NewMiddleware(nil, cfg)
	auth := sessionAuth{Method: "cloudflare", AssertionHash: assertionHash("verified-token"), AssertionExpiry: time.Now().Add(time.Minute).Unix()}
	encoded, err := encryptSession(cfg.SessionSecret(), "user", nil, time.Minute, auth)
	if err != nil {
		t.Fatal(err)
	}
	var sawUser bool
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { sawUser = GetUser(r.Context()) != nil })
	// No assertion: an Access-bypassed path or a direct-origin request.
	req := httptest.NewRequest(http.MethodGet, "https://wick.example.com/x/public", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: encoded})
	w := httptest.NewRecorder()
	m.Session(next).ServeHTTP(w, req)
	if sawUser {
		t.Fatal("unbound request authenticated")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName() && c.MaxAge < 0 {
			t.Fatal("cloudflare session wiped by a request without its assertion")
		}
	}
	// A tampered cookie is still wiped.
	req = httptest.NewRequest(http.MethodGet, "https://wick.example.com/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: encoded + "x"})
	w = httptest.NewRecorder()
	m.Session(next).ServeHTTP(w, req)
	wiped := false
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName() && c.MaxAge < 0 {
			wiped = true
		}
	}
	if !wiped {
		t.Fatal("tampered cookie kept")
	}
}
