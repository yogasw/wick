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
	reverify  int
	required  bool
	login     bool
}

func (c policyConfig) PasskeyRequired() bool     { return c.required }
func (c policyConfig) PasskeyLoginEnabled() bool { return c.login }

func (c policyConfig) SSORequired() bool                         { return c.mandatory }
func (c policyConfig) PasskeyEnabled() bool                      { return c.passkey }
func (c policyConfig) PasskeyReverifyHours() int                 { return c.reverify }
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
		h := &Handler{cfg: policyConfig{mandatory: mandatory, passkey: true, login: true}, sso: providers}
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

func TestPasskeyReverifyGate(t *testing.T) {
	db := newLoginSQLite(t)
	owner := &entity.User{ID: "u-pk", Email: "pk@example.com", Name: "PK", Role: entity.RoleUser, Approved: true}
	plain := &entity.User{ID: "u-plain", Email: "plain@example.com", Name: "Plain", Role: entity.RoleUser, Approved: true}
	for _, u := range []*entity.User{owner, plain} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&entity.Passkey{ID: "k1", UserID: owner.ID, Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	cfg := policyConfig{passkey: true, reverify: 24}
	m := NewMiddleware(NewService(db, ""), cfg)
	cookie := func(uid string, passkeyAt time.Time) *http.Cookie {
		auth := sessionAuth{SID: testSessionRow(t, db, uid)}
		if !passkeyAt.IsZero() {
			auth.PasskeyAt = passkeyAt.Unix()
		}
		v, err := encryptSession(cfg.SessionSecret(), uid, nil, time.Hour, auth)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: sessionCookieName(), Value: v}
	}
	run := func(mw *Middleware, method, path, accept string, c *http.Cookie) (*httptest.ResponseRecorder, bool) {
		var saw bool
		req := httptest.NewRequest(method, "https://wick.example.com"+path, nil)
		req.Header.Set("Accept", accept)
		req.AddCookie(c)
		w := httptest.NewRecorder()
		mw.Session(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { saw = GetUser(r.Context()) != nil })).ServeHTTP(w, req)
		return w, saw
	}
	html := "text/html,application/xhtml+xml"

	// Never verified, owns a passkey: pages redirect to the verify screen.
	w, saw := run(m, "GET", "/agents?x=1", html, cookie(owner.ID, time.Time{}))
	if saw || w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/auth/passkey/verify?next=%2Fagents%3Fx%3D1") {
		t.Fatalf("stale page: code=%d loc=%q saw=%v", w.Code, w.Header().Get("Location"), saw)
	}
	// API / fetch calls get a 401 instead of an HTML redirect.
	if w, saw = run(m, "POST", "/api/x", "application/json", cookie(owner.ID, time.Time{})); saw || w.Code != http.StatusUnauthorized {
		t.Fatalf("stale api: code=%d saw=%v", w.Code, saw)
	}
	// Verified 25h ago with a 24h window: asked again.
	if w, _ = run(m, "GET", "/", html, cookie(owner.ID, time.Now().Add(-25*time.Hour))); w.Code != http.StatusSeeOther {
		t.Fatalf("expired proof not re-asked: %d", w.Code)
	}
	// Verified 1h ago: through.
	if _, saw = run(m, "GET", "/", html, cookie(owner.ID, time.Now().Add(-time.Hour))); !saw {
		t.Fatal("fresh proof blocked")
	}
	// The verify flow itself stays reachable with the user populated.
	if _, saw = run(m, "GET", "/auth/passkey/verify", html, cookie(owner.ID, time.Time{})); !saw {
		t.Fatal("verify page gated")
	}
	// No passkey on the account: never asked.
	if _, saw = run(m, "GET", "/", html, cookie(plain.ID, time.Time{})); !saw {
		t.Fatal("user without passkey gated")
	}
	// Interval 0 or passkeys disabled: gate off.
	for _, off := range []policyConfig{{passkey: true}, {reverify: 24}} {
		if _, saw = run(NewMiddleware(NewService(db, ""), off), "GET", "/", html, cookie(owner.ID, time.Time{})); !saw {
			t.Fatalf("gate active with %+v", off)
		}
	}
	// Removing the last passkey lifts the gate once the cache is invalidated.
	if err := db.Where("user_id = ?", owner.ID).Delete(&entity.Passkey{}).Error; err != nil {
		t.Fatal(err)
	}
	m.forgetPasskeyOwner(owner.ID)
	if _, saw = run(m, "GET", "/", html, cookie(owner.ID, time.Time{})); !saw {
		t.Fatal("gate kept after the passkey was removed")
	}
}

func TestMarkPasskeyVerifiedKeepsBindingAndExpiry(t *testing.T) {
	cfg := policyConfig{}
	m := NewMiddleware(nil, cfg)
	exp := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	auth := sessionAuth{Method: "cloudflare", AssertionHash: "h", Email: "a@example.com"}
	v, err := encryptSessionUntil(cfg.SessionSecret(), "u1", []string{"t1"}, exp, auth)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "https://wick.example.com/auth/passkey/verify/finish", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: v})
	w := httptest.NewRecorder()
	if err := m.markPasskeyVerified(w, req, true); err != nil {
		t.Fatal(err)
	}
	var out sessionPayload
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName() {
			out, err = decryptSessionPayload(cfg.SessionSecret(), c.Value)
		}
	}
	if err != nil || out.UID != "u1" || out.Exp != exp.Unix() || out.Auth.AssertionHash != "h" || out.Auth.Method != "cloudflare" || out.Auth.PasskeyAt == 0 {
		t.Fatalf("rewritten session = %+v (err %v)", out, err)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/agents?x=1":       "/agents?x=1",
		"":                  "/",
		"//evil.example":    "/",
		"/\\evil.example":   "/",
		"https://evil.test": "/",
		"/a\r\nSet-Cookie":  "/",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPasskeyStepUp(t *testing.T) {
	cfg := policyConfig{passkey: true}
	h := &Handler{cfg: cfg, midd: NewMiddleware(nil, cfg)}
	req := func(auth sessionAuth) *http.Request {
		v, err := encryptSession(cfg.SessionSecret(), "u1", nil, time.Hour, auth)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/profile/passkeys/begin", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: v})
		return r
	}
	now, old := time.Now().Unix(), time.Now().Add(-time.Hour).Unix()
	none := &passkeyUser{user: &entity.User{ID: "u1"}}
	some := &passkeyUser{user: &entity.User{ID: "u1"}, creds: []webauthn.Credential{{ID: []byte("k")}}}
	cases := []struct {
		name   string
		u      *passkeyUser
		auth   sessionAuth
		ok     bool
		header string
	}{
		{"first passkey, fresh sign-in", none, sessionAuth{LoginAt: now}, true, ""},
		{"first passkey, old sign-in", none, sessionAuth{LoginAt: old}, false, "X-Wick-Reauth"},
		{"first passkey, pre-LoginAt session", none, sessionAuth{}, false, "X-Wick-Reauth"},
		{"more passkeys, no proof", some, sessionAuth{LoginAt: now}, false, "X-Wick-Passkey-Required"},
		{"more passkeys, old proof", some, sessionAuth{PasskeyAt: old}, false, "X-Wick-Passkey-Required"},
		{"more passkeys, fresh proof", some, sessionAuth{PasskeyAt: now}, true, ""},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		if got := h.stepUpOK(w, req(c.auth), c.u); got != c.ok {
			t.Fatalf("%s: ok=%v want %v", c.name, got, c.ok)
		}
		if !c.ok && (w.Code != http.StatusPreconditionRequired || w.Header().Get(c.header) == "") {
			t.Fatalf("%s: code=%d header %s missing", c.name, w.Code, c.header)
		}
	}
}

func TestDeletePasskeyNeedsFreshProof(t *testing.T) {
	db := newLoginSQLite(t)
	u := &entity.User{ID: "u-del", Email: "del@example.com", Name: "Del", Role: entity.RoleUser, Approved: true}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	if err := db.Create(&entity.Passkey{ID: id, UserID: u.ID, Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	cfg := policyConfig{passkey: true}
	h := &Handler{cfg: cfg, svc: NewService(db, ""), midd: NewMiddleware(NewService(db, ""), cfg)}
	del := func(auth sessionAuth) *httptest.ResponseRecorder {
		v, _ := encryptSession(cfg.SessionSecret(), u.ID, nil, time.Hour, auth)
		r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/profile/passkeys/delete", strings.NewReader("id="+id))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: v})
		r = r.WithContext(WithUser(r.Context(), u, nil))
		w := httptest.NewRecorder()
		h.deletePasskey(w, r)
		return w
	}
	if w := del(sessionAuth{LoginAt: time.Now().Unix()}); !strings.HasPrefix(w.Header().Get("Location"), "/auth/passkey/verify") {
		t.Fatalf("delete without proof: Location %q", w.Header().Get("Location"))
	}
	var n int64
	db.Model(&entity.Passkey{}).Where("user_id = ?", u.ID).Count(&n)
	if n != 1 {
		t.Fatal("passkey removed without a fresh proof")
	}
	if w := del(sessionAuth{PasskeyAt: time.Now().Unix()}); w.Header().Get("Location") != "/profile/passkeys" {
		t.Fatalf("delete with proof: Location %q", w.Header().Get("Location"))
	}
	db.Model(&entity.Passkey{}).Where("user_id = ?", u.ID).Count(&n)
	if n != 0 {
		t.Fatal("passkey not removed after a fresh proof")
	}
}

// Passkey sign-in (the login page button) has its own switch, off by default;
// enrolment and re-verification keep working without it.
func TestPasskeyLoginHasItsOwnSwitch(t *testing.T) {
	page := func(cfg policyConfig) string {
		h := &Handler{cfg: cfg, sso: sso.NewService(newLoginSQLite(t))}
		w := httptest.NewRecorder()
		h.loginPage(w, httptest.NewRequest("GET", "https://wick.example.com/auth/login", nil))
		return w.Body.String()
	}
	if strings.Contains(page(policyConfig{passkey: true}), `id="passkey-login"`) {
		t.Fatal("passkey sign-in shown while its switch is off")
	}
	if !strings.Contains(page(policyConfig{passkey: true, login: true}), `id="passkey-login"`) {
		t.Fatal("passkey sign-in hidden while switched on")
	}
	if strings.Contains(page(policyConfig{passkey: true, login: true, mandatory: true}), `id="passkey-login"`) {
		t.Fatal("passkey sign-in shown while SSO is required")
	}
	if strings.Contains(page(policyConfig{login: true}), `id="passkey-login"`) {
		t.Fatal("passkey sign-in shown while passkeys are disabled")
	}

	req := func(path string) *http.Request {
		return httptest.NewRequest(http.MethodPost, "https://wick.example.com"+path, nil)
	}
	off := &Handler{cfg: policyConfig{passkey: true}}
	w := httptest.NewRecorder()
	off.beginPasskeyLogin(w, req("/auth/passkey/begin"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("login begin with the switch off = %d, want 403", w.Code)
	}
	// Enrolment is not gated by the login switch.
	w = httptest.NewRecorder()
	if !off.passkeyAllowed(w, req("/profile/passkeys/begin"), false) {
		t.Fatalf("enrolment refused with the login switch off: %d", w.Code)
	}
}
