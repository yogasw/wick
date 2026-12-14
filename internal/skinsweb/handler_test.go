package skinsweb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/pkg/skins"
)

const skinJSON = `{"scope":%q,"files":{
 "manifest.json":"{\"key\":\"space\",\"label\":\"Space\",\"base\":\"github-dark\"}",
 "tokens.css":".wick-skin-space{--color-navy-800: 11 15 42;}",
 "assets/stars.png":"base64:iVBORw0KGgo="}}`

func setup(t *testing.T) (*http.ServeMux, *skins.Store) {
	t.Helper()
	store := skins.NewStore(t.TempDir(), nil)
	mux := http.NewServeMux()
	(&Handler{Store: store}).Register(mux)
	return mux, store
}

func do(mux *http.ServeMux, u *entity.User, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if u != nil {
		req = req.WithContext(login.WithUser(context.Background(), u, nil))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func body(scope string) string { return strings.Replace(skinJSON, "%q", `"`+scope+`"`, 1) }

var (
	alice = &entity.User{ID: "user-a", Role: entity.RoleUser}
	bob   = &entity.User{ID: "user-b", Role: entity.RoleUser}
	admin = &entity.User{ID: "user-admin", Role: entity.RoleAdmin}
)

func TestUserInstallsAndServesOwnSkinOnly(t *testing.T) {
	mux, _ := setup(t)
	if rec := do(mux, alice, "POST", "/api/skins", body("user")); rec.Code != 200 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	rec := do(mux, alice, "GET", "/skins/me/space/skin.css", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "--color-navy-800") {
		t.Fatalf("owner css: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Fatalf("content-type %q", ct)
	}
	if rec := do(mux, alice, "GET", "/skins/me/space/assets/stars.png", ""); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("owner asset: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := do(mux, bob, "GET", "/skins/me/space/skin.css", ""); rec.Code != 404 {
		t.Fatalf("other user got %d, want 404", rec.Code)
	}
	if rec := do(mux, nil, "GET", "/skins/me/space/skin.css", ""); rec.Code != 404 {
		t.Fatalf("guest got %d, want 404", rec.Code)
	}
	// bob cannot see or delete alice's skin
	rec = do(mux, bob, "GET", "/api/skins", "")
	if strings.Contains(rec.Body.String(), `"space"`) {
		t.Fatalf("bob lists alice's skin: %s", rec.Body)
	}
	if rec := do(mux, bob, "DELETE", "/api/skins/user/space", ""); rec.Code != 404 {
		t.Fatalf("bob delete got %d, want 404", rec.Code)
	}
	if rec := do(mux, alice, "DELETE", "/api/skins/user/space", ""); rec.Code != 200 {
		t.Fatalf("alice delete got %d", rec.Code)
	}
}

func TestGlobalSkinsAdminOnly(t *testing.T) {
	mux, _ := setup(t)
	if rec := do(mux, alice, "POST", "/api/skins", body("global")); rec.Code != 403 {
		t.Fatalf("user global install got %d, want 403", rec.Code)
	}
	if rec := do(mux, admin, "POST", "/api/skins", body("global")); rec.Code != 200 {
		t.Fatalf("admin global install: %d %s", rec.Code, rec.Body)
	}
	if rec := do(mux, nil, "GET", "/skins/global/space/skin.css", ""); rec.Code != 200 {
		t.Fatalf("guest global css got %d", rec.Code)
	}
	if rec := do(mux, alice, "DELETE", "/api/skins/global/space", ""); rec.Code != 403 {
		t.Fatalf("user global delete got %d, want 403", rec.Code)
	}
}

func TestInstallRefusals(t *testing.T) {
	mux, _ := setup(t)
	if rec := do(mux, nil, "POST", "/api/skins", body("user")); rec.Code != 401 {
		t.Fatalf("guest install got %d", rec.Code)
	}
	req := httptest.NewRequest("POST", "/api/skins", strings.NewReader("scope=user"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(login.WithUser(context.Background(), alice, nil))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form post got %d, want 415", rec.Code)
	}
	bad := strings.Replace(body("user"), `.wick-skin-space{`, `@import \"https://example.com/x.css\"; .a{`, 1)
	rec = do(mux, alice, "POST", "/api/skins", bad)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad css got %d %s", rec.Code, rec.Body)
	}
	var out struct{ Errors []string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Errors) == 0 {
		t.Fatal("no errors reported")
	}
	trav := strings.Replace(body("user"), `"assets/stars.png"`, `"../../x.png"`, 1)
	if rec := do(mux, alice, "POST", "/api/skins", trav); rec.Code != 400 {
		t.Fatalf("traversal got %d", rec.Code)
	}
}

func TestValidateEndpoint(t *testing.T) {
	mux, _ := setup(t)
	rec := do(mux, alice, "POST", "/api/skins/validate", body("user"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"valid":true`) {
		t.Fatalf("validate: %d %s", rec.Code, rec.Body)
	}
}

func TestDisabledServesNothing(t *testing.T) {
	store := skins.NewStore(t.TempDir(), func() bool { return false })
	mux := http.NewServeMux()
	(&Handler{Store: store}).Register(mux)
	if rec := do(mux, admin, "POST", "/api/skins", body("global")); rec.Code != 200 {
		t.Fatalf("install while disabled: %d", rec.Code)
	}
	if rec := do(mux, nil, "GET", "/skins/global/space/skin.css", ""); rec.Code != 404 {
		t.Fatalf("disabled css got %d, want 404", rec.Code)
	}
}

func TestAppSkinScreenServedToOwnerOnly(t *testing.T) {
	mux, store := setup(t)
	files := map[string][]byte{
		"manifest.json":  []byte(`{"key":"desk","label":"Desk","type":"app","base":"github-dark"}`),
		"app/index.html": []byte(`<html><head><title>x</title></head><body><div id="root"></div><script src="app.js"></script></body></html>`),
		"app/app.js":     []byte(`console.log("hi")`),
	}
	sk, errs, err := store.Install(skins.ScopeUser, alice.ID, files)
	if err != nil || len(errs) != 0 {
		t.Fatalf("install: %v %v", err, errs)
	}
	rec := do(mux, alice, "GET", "/skins/me/desk/app/app.js", "")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("owner js: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := do(mux, bob, "GET", "/skins/me/desk/app/app.js", ""); rec.Code != 404 {
		t.Fatalf("another user must not get the screen: %d", rec.Code)
	}
	if rec := do(mux, alice, "GET", "/skins/me/desk/app/../manifest.json", ""); rec.Code == 200 {
		t.Fatal("traversal served")
	}

	th, ok := store.Theme(sk.ID)
	if !ok {
		t.Fatal("theme")
	}
	h := &Handler{Store: store}
	req := httptest.NewRequest("GET", "/", nil).WithContext(login.WithUser(context.Background(), alice, nil))
	w := httptest.NewRecorder()
	if !h.ServeHome(w, req, th) {
		t.Fatal("owner home not served")
	}
	out := w.Body.String()
	if !strings.Contains(out, `<html class="theme-github-dark wick-skin wick-skin-desk dark">`) {
		t.Errorf("theme classes missing: %s", out[:80])
	}
	if !strings.Contains(out, `<head><base href="/skins/me/desk/app/">`) {
		t.Errorf("base missing: %s", out)
	}
	if i, j := strings.Index(out, "data-wick-skin-switcher"), strings.Index(out, "</body>"); i < 0 || i > j {
		t.Errorf("skin button must sit inside body: %s", out)
	}
	req = httptest.NewRequest("GET", "/", nil).WithContext(login.WithUser(context.Background(), bob, nil))
	if h.ServeHome(httptest.NewRecorder(), req, th) {
		t.Fatal("another user's app skin must not become their home")
	}
}

func TestInjectHomeWithoutHeadOrBody(t *testing.T) {
	got := string(injectHome([]byte(`<p>x</p>`), `<base>`, []byte(`<i>`)))
	if got != `<base><p>x</p><i>` {
		t.Fatalf("got %q", got)
	}
}
