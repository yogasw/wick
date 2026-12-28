package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
)

// pluginsMux wires the real admin routes, so the test covers the route and
// its admin gate, not just the page handler.
func pluginsMux(t *testing.T, users ...*entity.User) (http.Handler, *login.Middleware) {
	t.Helper()
	_, _, db := newAdminConnectorsHandler(t)
	for _, u := range users {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Exercise the real browser-session middleware with the fresh-install
	// passkey policy (disabled). The login package tests the enabled policy.
	midd := login.NewMiddleware(login.NewService(db, ""), testSecrets{})
	mux := http.NewServeMux()
	(&Handler{}).Register(mux, midd)
	return midd.Session(mux), midd
}

func getAs(t *testing.T, mux http.Handler, midd *login.Middleware, path string, u *entity.User) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if u != nil {
		session := httptest.NewRecorder()
		if err := midd.SetSessionCookie(session, req, u.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		for _, cookie := range session.Result().Cookies() {
			req.AddCookie(cookie)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// withPluginsBundle pins what manager.SPAMount reports, so the page does
// not depend on whether the FE bundle was built where the test runs.
func withPluginsBundle(t *testing.T, assetURL string) {
	t.Helper()
	prev := pluginsSPAMount
	pluginsSPAMount = func() (string, string) { return assetURL, "/manager" }
	t.Cleanup(func() { pluginsSPAMount = prev })
}

func TestAdminPluginsPageForAdmin(t *testing.T) {
	withPluginsBundle(t, "/manager/_app/assets/index-test.js")
	admin := &entity.User{ID: "a1", Name: "Admin", Role: entity.RoleAdmin, Approved: true}
	mux, midd := pluginsMux(t, admin)
	rec := getAs(t, mux, midd, "/admin/plugins", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`data-embed="plugins"`, `src="/manager/_app/assets/index-test.js"`, `href="/admin/plugins"`, "Admin · Plugins"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

// Without a built bundle the page still renders in the admin chrome and
// says how to build it, instead of mounting a script that 404s.
func TestAdminPluginsPageWithoutBundle(t *testing.T) {
	withPluginsBundle(t, "")
	admin := &entity.User{ID: "a1", Name: "Admin", Role: entity.RoleAdmin, Approved: true}
	mux, midd := pluginsMux(t, admin)
	rec := getAs(t, mux, midd, "/admin/plugins", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Manager bundle not built yet") || !strings.Contains(body, "Admin · Plugins") {
		t.Errorf("body missing the not-built notice or the admin chrome")
	}
	if strings.Contains(body, `data-embed="plugins"`) {
		t.Errorf("body mounts the SPA without a bundle")
	}
}

// A non-admin gets exactly what every other /admin page gives them.
func TestAdminPluginsPageNonAdminMatchesOtherAdminPages(t *testing.T) {
	user := &entity.User{ID: "u1", Name: "User", Role: entity.RoleUser, Approved: true}
	mux, midd := pluginsMux(t, user)
	for _, u := range []*entity.User{user, nil} {
		got := getAs(t, mux, midd, "/admin/plugins", u)
		ref := getAs(t, mux, midd, "/admin/tags", u)
		if got.Code != ref.Code || got.Header().Get("Location") != ref.Header().Get("Location") {
			t.Errorf("user=%v: /admin/plugins = %d %q, /admin/tags = %d %q", u != nil,
				got.Code, got.Header().Get("Location"), ref.Code, ref.Header().Get("Location"))
		}
		if got.Code == http.StatusOK {
			t.Errorf("user=%v: /admin/plugins served the page", u != nil)
		}
	}
}
