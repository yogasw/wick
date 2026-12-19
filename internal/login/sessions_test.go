package login

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/sso"
	"gorm.io/gorm"
)

// testSessionRow inserts a live UserSession for uid and returns its id.
func testSessionRow(t *testing.T, db *gorm.DB, uid string) string {
	t.Helper()
	id, err := randomID()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := db.Create(&entity.UserSession{ID: id, UserID: uid, CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

type sessionFixture struct {
	t    *testing.T
	db   *gorm.DB
	cfg  policyConfig
	m    *Middleware
	h    *Handler
	user *entity.User
}

func newSessionFixture(t *testing.T, cfg policyConfig) *sessionFixture {
	t.Helper()
	db := newLoginSQLite(t)
	u := &entity.User{ID: "u-dev", Email: "dev@example.com", Name: "Dev", Role: entity.RoleUser, Approved: true}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewService(db, "")
	m := NewMiddleware(svc, cfg)
	return &sessionFixture{t: t, db: db, cfg: cfg, m: m, h: &Handler{svc: svc, midd: m, cfg: cfg}, user: u}
}

// login signs the fixture user in through SetSessionCookie (with auth
// tweaks) and returns the cookie a browser would hold.
func (f *sessionFixture) login(ua string, tweak func(*sessionAuth)) *http.Cookie {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/auth/login-password", nil)
	r.Header.Set("User-Agent", ua)
	auth := sessionAuth{}
	if tweak != nil {
		tweak(&auth)
	}
	w := httptest.NewRecorder()
	if err := f.m.setSessionCookie(w, r, f.user.ID, nil, true, auth); err != nil {
		f.t.Fatal(err)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName() {
			return c
		}
	}
	f.t.Fatal("no session cookie written")
	return nil
}

// serve runs handler behind the Session middleware, like the real mux.
func (f *sessionFixture) serve(handler http.HandlerFunc, method, target string, c *http.Cookie, form url.Values) *httptest.ResponseRecorder {
	f.t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	r := httptest.NewRequest(method, "https://wick.example.com"+target, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	r.Header.Set("Accept", "text/html")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.m.Session(handler).ServeHTTP(w, r)
	return w
}

func (f *sessionFixture) signedIn(c *http.Cookie) bool {
	var saw bool
	f.serve(func(_ http.ResponseWriter, r *http.Request) { saw = GetUser(r.Context()) != nil }, http.MethodGet, "/", c, nil)
	return saw
}

func wiped(w *httptest.ResponseRecorder) bool {
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName() && c.MaxAge < 0 {
			return true
		}
	}
	return false
}

func TestSessionCookieNeedsLiveRow(t *testing.T) {
	f := newSessionFixture(t, policyConfig{})
	c := f.login("Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) Chrome/120.0 Safari/537.36", nil)
	if !f.signedIn(c) {
		t.Fatal("fresh session refused")
	}
	var row entity.UserSession
	if err := f.db.Where("user_id = ?", f.user.ID).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Method != "password" || DeviceLabel(row.UserAgent) != "Chrome · macOS" {
		t.Fatalf("row = %+v", row)
	}

	// A cookie from before sessions were tracked is refused and wiped.
	legacy, err := encryptSession(f.cfg.SessionSecret(), f.user.ID, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w := f.serve(func(_ http.ResponseWriter, r *http.Request) {
		if GetUser(r.Context()) != nil {
			t.Fatal("legacy cookie authenticated")
		}
	}, http.MethodGet, "/", &http.Cookie{Name: sessionCookieName(), Value: legacy}, nil)
	if !wiped(w) {
		t.Fatal("legacy cookie kept")
	}

	// Signing the device out stops the cookie at once in this process.
	if _, err := f.m.revokeSessions(t.Context(), f.user.ID, []string{row.ID}, ""); err != nil {
		t.Fatal(err)
	}
	w = f.serve(func(_ http.ResponseWriter, r *http.Request) {
		if GetUser(r.Context()) != nil {
			t.Fatal("revoked session authenticated")
		}
	}, http.MethodGet, "/", c, nil)
	if !wiped(w) {
		t.Fatal("revoked cookie kept")
	}
}

func TestSessionRevokedElsewhereStopsAfterCache(t *testing.T) {
	f := newSessionFixture(t, policyConfig{})
	c := f.login("curl/8", nil)
	if !f.signedIn(c) {
		t.Fatal("fresh session refused")
	}
	// Another process revokes the row: this one notices once its cache ages.
	if err := f.db.Model(&entity.UserSession{}).Where("user_id = ?", f.user.ID).Update("revoked_at", time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	f.m.sessions.mu.Lock()
	for k, e := range f.m.sessions.rows {
		e.at = time.Now().Add(-2 * sessionCacheTTL)
		f.m.sessions.rows[k] = e
	}
	f.m.sessions.mu.Unlock()
	if f.signedIn(c) {
		t.Fatal("session revoked elsewhere still accepted after the cache window")
	}
}

func TestLogoutAndRevokeOthers(t *testing.T) {
	f := newSessionFixture(t, policyConfig{})
	a := f.login("Mozilla/5.0 (Windows NT 10.0) Firefox/120.0", nil)
	b := f.login("Mozilla/5.0 (iPhone; CPU iPhone OS 17_0) Safari/604.1", nil)
	c := f.login("curl/8", nil)
	w := f.serve(f.h.revokeOtherDevices, http.MethodPost, "/profile/devices/revoke-others", a, url.Values{})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("revoke-others = %d %s", w.Code, w.Body.String())
	}
	if !f.signedIn(a) || f.signedIn(b) || f.signedIn(c) {
		t.Fatal("revoke-others must keep only the current browser")
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/auth/logout", nil)
	r.AddCookie(a)
	f.h.logout(w, r)
	if f.signedIn(a) {
		t.Fatal("a copied cookie still works after sign-out")
	}
}

func TestPasskeyRequiredGate(t *testing.T) {
	f := newSessionFixture(t, policyConfig{passkey: true, required: true})
	c := f.login("curl/8", func(a *sessionAuth) { a.LoginAt = time.Now().Unix() })
	w := f.serve(func(http.ResponseWriter, *http.Request) { t.Fatal("reached the app without a passkey") }, http.MethodGet, "/agents", c, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/profile/passkeys?required=1" {
		t.Fatalf("gate: %d %q", w.Code, w.Header().Get("Location"))
	}
	var saw bool
	f.serve(func(_ http.ResponseWriter, r *http.Request) { saw = GetUser(r.Context()) != nil }, http.MethodGet, "/profile/passkeys", c, nil)
	if !saw {
		t.Fatal("enrol page gated")
	}
	// An admin viewing as this user is not held at the enrol page.
	view := f.login("curl/8", func(a *sessionAuth) { a.ViewAs = true; a.PasskeyAt = time.Now().Unix() })
	if !f.signedIn(view) {
		t.Fatal("view-as session held at the enrol gate")
	}
	// Off while passkeys are disabled.
	f.m.secrets = policyConfig{passkey: false, required: true}
	if !f.signedIn(c) {
		t.Fatal("requirement applied with passkeys disabled")
	}
	// Satisfied once a passkey exists.
	f.m.secrets = policyConfig{passkey: true, required: true}
	if err := f.db.Create(&entity.Passkey{ID: "k-dev", UserID: f.user.ID, Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	f.m.forgetPasskeyOwner(f.user.ID)
	ok := f.login("curl/8", func(a *sessionAuth) { a.PasskeyAt = time.Now().Unix() })
	if !f.signedIn(ok) {
		t.Fatal("account with a passkey still gated")
	}
}

func TestApprovalFromAnotherDevice(t *testing.T) {
	f := newSessionFixture(t, policyConfig{passkey: true, reverify: 24})
	if err := f.db.Create(&entity.Passkey{ID: "k-dev", UserID: f.user.ID, Credential: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	old := f.login("Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) Chrome/120.0 Safari/537.36", func(a *sessionAuth) { a.PasskeyAt = time.Now().Unix() })
	fresh := f.login("Mozilla/5.0 (Windows NT 10.0) Chrome/120.0 Safari/537.36", nil)

	// The new browser is held at the passkey gate...
	if f.signedIn(fresh) {
		t.Fatal("unverified browser passed the gate")
	}
	// ...and the account menu of the old one lights up for the new sign-in.
	oldSID := f.m.currentSessionID(cookieReq(old))
	if n := f.m.deviceAlertCount(f.user.ID, oldSID); n != 1 {
		t.Fatalf("alert count = %d, want 1 (new sign-in)", n)
	}

	request := func() (id string, code int) {
		w := f.serve(f.h.requestApproval, http.MethodPost, approvalRequestPath, fresh, url.Values{})
		if w.Code != http.StatusOK {
			t.Fatalf("request = %d %s", w.Code, w.Body.String())
		}
		var out struct {
			ID   string `json:"id"`
			Code int    `json:"code"`
		}
		decodeJSON(t, w, &out)
		return out.ID, out.Code
	}
	status := func(id string) (string, *httptest.ResponseRecorder) {
		w := f.serve(f.h.approvalStatus, http.MethodGet, approvalStatusPath+"?id="+id+"&next=%2Fagents", fresh, nil)
		var out struct {
			Status   string `json:"status"`
			Redirect string `json:"redirect"`
		}
		decodeJSON(t, w, &out)
		return out.Status, w
	}

	// Wrong number: refused and the waiting browser is signed out.
	id, code := request()
	if s, _ := status(id); s != "pending" {
		t.Fatalf("status = %s", s)
	}
	f.m.forgetDeviceAlert(f.user.ID)
	if n := f.m.deviceAlertCount(f.user.ID, oldSID); n != 2 {
		t.Fatalf("alert count = %d, want 2 (sign-in + request)", n)
	}
	w := f.serve(f.h.approveDevice, http.MethodPost, "/profile/devices/approve", old, url.Values{"id": {id}, "code": {itoa(code + 100)}})
	if w.Code != http.StatusConflict {
		t.Fatalf("wrong code = %d", w.Code)
	}
	if s, _ := status(id); s == "approved" {
		t.Fatal("wrong number approved")
	}
	var revoked int64
	f.db.Model(&entity.UserSession{}).Where("user_id = ? AND revoked_at IS NOT NULL", f.user.ID).Count(&revoked)
	if revoked != 1 {
		t.Fatalf("waiting browser not signed out after a wrong number (revoked=%d)", revoked)
	}

	// Fresh attempt from a new browser, right number.
	fresh = f.login("Mozilla/5.0 (Windows NT 10.0) Chrome/120.0 Safari/537.36", nil)
	id, code = request()
	// Approving needs a passkey proof from the last minutes on the approver.
	stale := f.login("curl/8", func(a *sessionAuth) { a.PasskeyAt = time.Now().Add(-time.Hour).Unix() })
	if w := f.serve(f.h.approveDevice, http.MethodPost, "/profile/devices/approve", stale, url.Values{"id": {id}, "code": {itoa(code)}}); w.Code != http.StatusPreconditionRequired && w.Code != http.StatusSeeOther {
		t.Fatalf("approve without fresh proof = %d", w.Code)
	}
	// The waiting browser cannot approve itself.
	if w := f.serve(f.h.approveDevice, http.MethodPost, "/profile/devices/approve", fresh, url.Values{"id": {id}, "code": {itoa(code)}}); w.Code == http.StatusOK {
		t.Fatal("a browser approved its own request")
	}
	if w := f.serve(f.h.approveDevice, http.MethodPost, "/profile/devices/approve", old, url.Values{"id": {id}, "code": {itoa(code)}}); w.Code != http.StatusOK {
		t.Fatalf("approve = %d %s", w.Code, w.Body.String())
	}
	s, sw := status(id)
	if s != "approved" {
		t.Fatalf("status after approval = %s", s)
	}
	var verified *http.Cookie
	for _, c := range sw.Result().Cookies() {
		if c.Name == sessionCookieName() {
			verified = c
		}
	}
	if verified == nil || !f.signedIn(verified) {
		t.Fatal("approved browser still held at the gate")
	}
	// Single use.
	if s, _ := status(id); s == "approved" {
		t.Fatal("approval reused")
	}
}

func TestDevicesPageAcknowledges(t *testing.T) {
	f := newSessionFixture(t, policyConfig{})
	a := f.login("curl/8", nil)
	f.login("Mozilla/5.0 (Linux; Android 14) Chrome/120.0 Mobile Safari/537.36", nil)
	sid := f.m.currentSessionID(cookieReq(a))
	if n := f.m.deviceAlertCount(f.user.ID, sid); n != 1 {
		t.Fatalf("alert = %d", n)
	}
	w := f.serve(f.h.devicesPage, http.MethodGet, "/profile/devices", a, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Chrome · Android") || !strings.Contains(w.Body.String(), "This device") {
		t.Fatalf("devices page = %d", w.Code)
	}
	if n := f.m.deviceAlertCount(f.user.ID, sid); n != 0 {
		t.Fatalf("alert after viewing = %d", n)
	}
}

func TestDeviceLabel(t *testing.T) {
	for ua, want := range map[string]string{
		"": "Unknown device",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36 Edg/120.0": "Edge · Windows",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Version/17.0 Mobile/15E148 Safari/604.1":   "Safari · iPhone",
		"Mozilla/5.0 (X11; Linux x86_64; rv:120.0) Gecko/20100101 Firefox/120.0":                                                "Firefox · Linux",
	} {
		if got := DeviceLabel(ua); got != want {
			t.Errorf("DeviceLabel(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestApprovalNumbers(t *testing.T) {
	for range 200 {
		code, choices, err := approvalNumbers()
		if err != nil || code < 10 || code > 99 || len(choices) != 3 {
			t.Fatalf("code=%d choices=%v err=%v", code, choices, err)
		}
		seen, has := map[int]bool{}, false
		for _, c := range choices {
			if seen[c] {
				t.Fatalf("duplicate choice in %v", choices)
			}
			seen[c] = true
			has = has || c == code
		}
		if !has {
			t.Fatalf("code %d not among %v", code, choices)
		}
	}
}

func cookieReq(c *http.Cookie) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "https://wick.example.com/", nil)
	r.AddCookie(c)
	return r
}

// decodeJSON fills out from a JSON response; a non-JSON body (an error page)
// leaves it zero.
func decodeJSON(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	_ = json.Unmarshal(w.Body.Bytes(), out)
}

func itoa(n int) string { return strconv.Itoa(n) }

// A browser that signs in again (Cloudflare token rotation, password
// re-login) replaces its session instead of piling up "new devices".
func TestSignInAgainReplacesSession(t *testing.T) {
	f := newSessionFixture(t, policyConfig{})
	other := f.login("curl/8", nil)
	first := f.login("Mozilla/5.0 (Windows NT 10.0) Chrome/120.0 Safari/537.36", nil)

	r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/auth/login-cloudflare", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0) Chrome/120.0 Safari/537.36")
	r.AddCookie(first)
	w := httptest.NewRecorder()
	if err := f.m.setSessionCookie(w, r, f.user.ID, nil, true, sessionAuth{Method: "sso"}); err != nil {
		t.Fatal(err)
	}
	var second *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName() {
			second = c
		}
	}
	if second == nil || !f.signedIn(second) {
		t.Fatal("re-sign-in did not produce a working session")
	}
	if f.signedIn(first) {
		t.Fatal("replaced session still works")
	}
	var live int64
	f.db.Model(&entity.UserSession{}).Where("user_id = ? AND revoked_at IS NULL", f.user.ID).Count(&live)
	if live != 2 {
		t.Fatalf("live sessions = %d, want 2 (other + replacement)", live)
	}
	// The first sign-in of that browser is new to the other device; the
	// replacement is not a second one.
	f.m.forgetDeviceAlert(f.user.ID)
	if n := f.m.deviceAlertCount(f.user.ID, f.m.currentSessionID(cookieReq(other))); n != 0 {
		t.Fatalf("alert = %d, want 0 (the only unacknowledged row was replaced)", n)
	}
}

// Required SSO must keep accepting Cloudflare Access sessions (bound to
// their assertion) as well as Google SSO ones.
func TestRequiredSSOKeepsCloudflareSessions(t *testing.T) {
	m := NewMiddleware(nil, policyConfig{mandatory: true})
	req := httptest.NewRequest(http.MethodGet, "https://wick.example.com/", nil)
	req.Header.Set("Cf-Access-Jwt-Assertion", "verified-token")
	cf := sessionAuth{Method: "cloudflare", AssertionHash: assertionHash("verified-token"), AssertionExpiry: time.Now().Add(time.Minute).Unix()}
	if !m.sessionAllowed(req, cf) {
		t.Fatal("cloudflare session refused under required SSO")
	}
	if !m.sessionAllowed(req, sessionAuth{Method: "sso"}) {
		t.Fatal("google SSO session refused under required SSO")
	}
	for _, method := range []string{"", "password", "passkey"} {
		if m.sessionAllowed(req, sessionAuth{Method: method}) {
			t.Fatalf("%q session accepted under required SSO", method)
		}
	}
}

// A browser that signs in again without its session cookie (the response of
// an earlier sign-in was lost, or it signed out) is still the same device:
// its older session is retired and it is not flagged as new.
func TestSameDeviceSignInReplacesSession(t *testing.T) {
	f := newSessionFixture(t, policyConfig{})
	other := f.login("curl/8", nil)
	otherSID := f.m.currentSessionID(cookieReq(other))

	dev := &http.Cookie{Name: deviceCookie, Value: strings.Repeat("ab", 16)}
	signIn := func() *http.Cookie {
		r := httptest.NewRequest(http.MethodPost, "https://wick.example.com/auth/passkey/finish", nil)
		r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0) Chrome/120.0 Safari/537.36")
		r.AddCookie(dev)
		w := httptest.NewRecorder()
		if err := f.m.setSessionCookie(w, r, f.user.ID, nil, true, sessionAuth{PasskeyAt: time.Now().Unix()}); err != nil {
			t.Fatal(err)
		}
		for _, c := range w.Result().Cookies() {
			if c.Name == deviceCookie {
				t.Fatal("a known device got a new device id")
			}
			if c.Name == sessionCookieName() {
				return c
			}
		}
		t.Fatal("no session cookie")
		return nil
	}
	first := signIn()  // its response "lost": the browser never stores it
	second := signIn() // same browser tries again
	if f.signedIn(first) {
		t.Fatal("the lost sign-in's session is still live")
	}
	if !f.signedIn(second) {
		t.Fatal("the retry did not sign in")
	}
	var live int64
	f.db.Model(&entity.UserSession{}).Where("user_id = ? AND revoked_at IS NULL", f.user.ID).Count(&live)
	if live != 2 {
		t.Fatalf("live sessions = %d, want 2 (other browser + this device once)", live)
	}
	f.m.forgetDeviceAlert(f.user.ID)
	if n := f.m.deviceAlertCount(f.user.ID, otherSID); n != 1 {
		t.Fatalf("alert = %d, want 1 (the device is new once, not per sign-in)", n)
	}
}

func TestLoginPageNamesTheDevice(t *testing.T) {
	f := newSessionFixture(t, policyConfig{})
	f.h.sso = sso.NewService(f.db)
	w := httptest.NewRecorder()
	f.h.loginPage(w, httptest.NewRequest(http.MethodGet, "https://wick.example.com/auth/login", nil))
	var got string
	for _, c := range w.Result().Cookies() {
		if c.Name == deviceCookie {
			got = c.Value
		}
	}
	if !validDeviceID(got) {
		t.Fatalf("login page did not issue a device id: %q", got)
	}
}
