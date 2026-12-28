package login

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/yogasw/wick/internal/entity"
)

func TestSensitivePasskeyScope(t *testing.T) {
	db := newLoginSQLite(t)
	for _, uid := range []string{"enrolled", "plain"} {
		if err := db.Create(&entity.User{ID: uid, Email: uid + "@example.com", Name: uid, Role: entity.RoleAdmin, Approved: true}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&entity.Passkey{ID: "k", UserID: "enrolled", Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	cfg := policyConfig{}
	m := NewMiddleware(NewService(db, ""), cfg)
	cookie := func(uid string) *http.Cookie {
		v, err := encryptSession(cfg.SessionSecret(), uid, nil, time.Hour, sessionAuth{SID: testSessionRow(t, db, uid)})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: sessionCookieName(), Value: v}
	}
	c := cookie("enrolled")
	req := func(method, path string, c *http.Cookie) *http.Request {
		r := httptest.NewRequest(method, "https://wick.example.com"+path, nil)
		r.AddCookie(c)
		return r
	}
	run := func(method, path string, c *http.Cookie) int {
		w := httptest.NewRecorder()
		m.Session(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })).ServeHTTP(w, req(method, path, c))
		return w.Code
	}
	for _, p := range []string{"/tools/webtty/tty/start", "/tools/webtty/tty/ws", "/tools/agents/api/providers/claude/default/terminal", "/tools/agents/api/providers/claude/default/terminal/id/ws", "/admin", "/admin/plugins/dev-mode", "/admin/plugins/dev-mode/settings", "/admin/advanced", "/admin/variables/passkey_enabled", "/admin/advanced/sso/policy"} {
		if got := run("POST", p, c); got != 428 {
			t.Fatalf("%s: %d", p, got)
		}
	}
	if !m.markSensitiveGrant(req("GET", "/", c), "enrolled", "webtty") {
		t.Fatal("grant failed")
	}
	if got := run("POST", "/tools/webtty/tty/start", c); got != 204 {
		t.Fatal(got)
	}
	if got := run("GET", "/tools/webtty/tty/ws", cookie("enrolled")); got != 428 {
		t.Fatal("grant crossed sessions", got)
	}
	if got := run("POST", "/tools/agents/api/providers/claude/default/terminal", c); got != 428 {
		t.Fatal("grant crossed purposes", got)
	}
	if !m.markSensitiveGrant(req("GET", "/", c), "enrolled", "admin-advanced") {
		t.Fatal("advanced grant failed")
	}
	for _, p := range []string{"/admin", "/admin/users", "/admin/plugins/dev-mode", "/admin/plugins/dev-mode/settings", "/admin/plugins/dev-mode/id/approve", "/admin/advanced", "/admin/advanced/authentication", "/admin/advanced/sso/policy", "/admin/variables/passkey_enabled"} {
		if got := run("POST", p, c); got != 204 {
			t.Fatalf("shared advanced %s: %d", p, got)
		}
	}
	if got := run("POST", "/admin/advanced/sso/policy", cookie("enrolled")); got != 428 {
		t.Fatal("advanced grant crossed sessions", got)
	}
	if got := run("POST", "/tools/agents/api/providers/claude/default/terminal", c); got != 428 {
		t.Fatal("advanced grant crossed terminal purposes", got)
	}
	if !m.sensitiveGrant(req("GET", "/", c), "enrolled", "plugin:control_plane") {
		t.Fatal("advanced grant not shared with admin plugin")
	}
	if m.sensitiveGrant(req("GET", "/", c), "other-user", "plugin:control_plane") {
		t.Fatal("advanced grant crossed users")
	}
	m.sensitiveGrants[sensitiveGrantKey(req("GET", "/", c), "enrolled", "admin-advanced")] = time.Now().Add(-time.Second)
	if got := run("POST", "/admin/advanced/sso/policy", c); got != 428 {
		t.Fatal("expired advanced grant accepted", got)
	}
	if got := run("POST", "/tools/webtty/tty/start", cookie("plain")); got != 204 {
		t.Fatal("non enrolled blocked", got)
	}
	m.sensitiveGrants[sensitiveGrantKey(req("GET", "/", c), "enrolled", "webtty")] = time.Now().Add(-time.Second)
	if got := run("GET", "/tools/webtty/tty/ws", c); got != 428 {
		t.Fatal("expired grant accepted", got)
	}
}

type sensitiveRequiredConfig struct{ policyConfig }

func (sensitiveRequiredConfig) SensitivePasskeyRequired(gate string) bool { return gate == "webtty" }
func TestSensitiveRequiredAndCeremonyPurposes(t *testing.T) {
	db := newLoginSQLite(t)
	u := &entity.User{ID: "plain", Email: "plain@example.com", Name: "Plain", Role: entity.RoleUser, Approved: true}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	cfg := sensitiveRequiredConfig{policyConfig{}}
	m := NewMiddleware(NewService(db, ""), cfg)
	r := httptest.NewRequest("POST", "https://wick.example.com/tools/webtty/tty/start", nil)
	r = r.WithContext(WithUser(r.Context(), u, nil))
	r.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: "session1"})
	w := httptest.NewRecorder()
	if m.RequireSensitivePasskey(w, r, "webtty") || w.Code != 428 || w.Header().Get("X-Wick-Passkey-Enrol") != "1" {
		t.Fatal(w.Code, w.Body.String())
	}
	if !m.RequireSensitivePasskey(httptest.NewRecorder(), r, "provider-terminal") {
		t.Fatal("required policy crossed scopes")
	}
	h := &Handler{svc: NewService(db, ""), cfg: cfg, midd: m}
	out := httptest.NewRecorder()
	h.saveCeremony(out, r, "stepup:webtty", u.ID, &webauthn.SessionData{Challenge: "a"}, map[string]any{})
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body.String())
	}
	for _, c := range out.Result().Cookies() {
		r.AddCookie(c)
	}
	if _, err := h.consumeCeremony(httptest.NewRecorder(), r, "stepup:provider-terminal", u.ID); err == nil {
		t.Fatal("cross-gate ceremony accepted")
	}
	if _, err := h.consumeCeremony(httptest.NewRecorder(), r, "verify", u.ID); err == nil {
		t.Fatal("sensitive challenge reused as generic verification")
	}
	if _, err := h.consumeCeremony(httptest.NewRecorder(), r, "stepup:webtty", u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.consumeCeremony(httptest.NewRecorder(), r, "stepup:webtty", u.ID); err == nil {
		t.Fatal("replay")
	}
}

func TestSensitiveGateMutationAndUpgradeDoNotRedirect(t *testing.T) {
	db := newLoginSQLite(t)
	u := &entity.User{ID: "enrolled", Email: "e@example.com", Name: "e", Role: entity.RoleUser, Approved: true}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&entity.Passkey{ID: "p", UserID: u.ID, Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	m := NewMiddleware(NewService(db, ""), policyConfig{})
	for _, method := range []string{"POST", "GET"} {
		r := httptest.NewRequest(method, "https://wick.example.com/tools/webtty/tty/ws", nil)
		r = r.WithContext(WithUser(r.Context(), u, nil))
		r.Header.Set("Accept", "text/html")
		if method == "GET" {
			r.Header.Set("Upgrade", "websocket")
		}
		r.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: "session"})
		w := httptest.NewRecorder()
		if m.RequireSensitivePasskey(w, r, "webtty") || w.Code != 428 || w.Header().Get("Location") != "" {
			t.Fatal(method, w.Code, w.Header())
		}
	}
}

type featureOnlyPolicyConfig struct{ policyConfig }

func (featureOnlyPolicyConfig) PasskeyPeriodicReverify() bool { return false }

func TestFeatureOnlyPasskeyProtectsAllAdmin(t *testing.T) {
	db := newLoginSQLite(t)
	u := &entity.User{ID: "admin", Email: "admin@example.com", Name: "Admin", Role: entity.RoleAdmin, Approved: true}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&entity.Passkey{ID: "key", UserID: u.ID, Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	cfg := featureOnlyPolicyConfig{policyConfig{passkey: true, reverify: 24}}
	m := NewMiddleware(NewService(db, ""), cfg)
	value, err := encryptSession(cfg.SessionSecret(), u.ID, nil, time.Hour, sessionAuth{SID: testSessionRow(t, db, u.ID)})
	if err != nil {
		t.Fatal(err)
	}
	req := func(path string) *http.Request {
		r := httptest.NewRequest("GET", "https://wick.example.com"+path, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: value})
		r.Header.Set("Accept", "text/html")
		return r
	}
	handler := m.Session(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, path := range []string{"/", "/administrator", "/api/plugin-tests"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req(path))
		if w.Code != 204 {
			t.Fatalf("%s blocked %d", path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req("/admin"))
	if w.Code != 303 || w.Header().Get("X-Wick-Sensitive-Passkey") != "admin-advanced" {
		t.Fatal(w.Code, w.Header())
	}
	if !m.markSensitiveGrant(req("/"), u.ID, "admin-advanced") {
		t.Fatal("missing grant")
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req("/admin/plugins/dev-mode"))
	if w.Code != 204 {
		t.Fatal(w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req("/tools/webtty/"))
	if w.Code != 303 || w.Header().Get("X-Wick-Sensitive-Passkey") != "webtty" {
		t.Fatal(w.Code, w.Header())
	}
}

func TestAdvancedRecheckOnlyReturnsExistingSessionGrant(t *testing.T) {
	cfg := policyConfig{passkey: true}
	m := NewMiddleware(nil, cfg)
	h := &Handler{cfg: cfg, midd: m}
	u := &entity.User{ID: "admin", Email: "admin@example.com", Role: entity.RoleAdmin, Approved: true}
	req := func(path, cookie string) *http.Request {
		r := httptest.NewRequest("GET", "https://wick.example.com"+path, nil)
		r = r.WithContext(WithUser(r.Context(), u, nil))
		r.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: cookie})
		return r
	}
	const verify = "/auth/passkey/verify?gate=admin-advanced&next=%2Fadmin%2Fadvanced"
	check := func(path, cookie string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.passkeyVerifyPage(w, req(path, cookie))
		return w
	}
	if w := check(verify+"&recheck=1", "a"); w.Code != http.StatusPreconditionRequired {
		t.Fatal("locked recheck granted access", w.Code)
	}
	if m.sensitiveGrant(req(verify, "a"), u.ID, "admin-advanced") {
		t.Fatal("recheck created a grant")
	}
	if w := check(verify, "a"); w.Code != 200 || strings.Contains(w.Body.String(), "data-explicit") || !strings.Contains(w.Body.String(), "passkey-cancel") || !strings.Contains(w.Body.String(), "passkey-recheck") {
		t.Fatal("advanced unlock does not auto-prompt or allow cancellation")
	}
	if w := check("/auth/passkey/verify?gate=webtty", "a"); !strings.Contains(w.Body.String(), "data-explicit") {
		t.Fatal("terminal gate unexpectedly auto-prompts")
	}
	if !m.markSensitiveGrant(req(verify, "a"), u.ID, "admin-advanced") {
		t.Fatal("could not set test grant")
	}
	if w := check(verify+"&recheck=1", "a"); w.Code != 200 || !strings.Contains(w.Body.String(), "/admin/advanced") {
		t.Fatal("existing grant not found", w.Code)
	}
	if w := check(verify, "a"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/advanced" {
		t.Fatal("already unlocked page prompts again", w.Code)
	}
	if w := check(verify+"&recheck=1", "b"); w.Code != http.StatusPreconditionRequired {
		t.Fatal("recheck crossed session", w.Code)
	}
	m.sensitiveGrants[sensitiveGrantKey(req(verify, "a"), u.ID, "admin-advanced")] = time.Now().Add(-time.Second)
	if w := check(verify+"&recheck=1", "a"); w.Code != http.StatusPreconditionRequired {
		t.Fatal("expired grant accepted", w.Code)
	}
}

func TestAdminPasskeyEnrollmentRequiredWhenEnabled(t *testing.T) {
	db := newLoginSQLite(t)
	u := &entity.User{ID: "unenrolled-admin", Email: "plain-admin@example.com", Role: entity.RoleAdmin, Approved: true}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		m := NewMiddleware(NewService(db, ""), policyConfig{passkey: enabled})
		r := httptest.NewRequest("GET", "https://wick.example.com/admin/plugins/dev-mode", nil)
		r = r.WithContext(WithUser(r.Context(), u, nil))
		r.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: "session"})
		r.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		allowed := m.RequireSensitivePasskey(w, r, AdminSensitiveGate(r))
		if enabled {
			if allowed || w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/profile/passkeys?required=1" {
				t.Fatal("admin without passkey was not required to enroll", w.Code, w.Header())
			}
		} else if !allowed {
			t.Fatal("fresh installation cannot enable passkeys", w.Code)
		}
	}
}

func TestRequireAdminPasskeyDirectRoute(t *testing.T) {
	db := newLoginSQLite(t)
	admin := &entity.User{ID: "direct-admin", Email: "direct@example.com", Role: entity.RoleAdmin, Approved: true}
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&entity.Passkey{ID: "direct-key", UserID: admin.ID, Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	m := NewMiddleware(NewService(db, ""), policyConfig{passkey: true})
	handler := m.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest("POST", "/admin/plugins/dev-mode/id/approve", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName(), Value: "session"})
	req = req.WithContext(WithUser(req.Context(), admin, nil))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusPreconditionRequired {
		t.Fatal("direct admin mutation bypassed verification", w.Code)
	}
	if !m.markSensitiveGrant(req, admin.ID, "admin-advanced") {
		t.Fatal("could not grant access")
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatal("verified admin blocked", w.Code)
	}
	other := *admin
	other.Role = entity.RoleUser
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req.WithContext(WithUser(req.Context(), &other, nil)))
	if w.Code != http.StatusForbidden {
		t.Fatal("non-admin accepted", w.Code)
	}
}
