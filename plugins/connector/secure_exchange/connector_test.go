package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"strings"
	"testing"

	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func TestFixedConnector(t *testing.T) {
	m := Module()
	if !m.Meta.Fixed || m.Meta.Key != key || len(m.AllOps()) != 3 {
		t.Fatal("expected one fixed connector with three operations")
	}
	if m.HTTP == nil || m.HTTPRoutes["GET /"] != "session" || m.HTTPRoutes["POST /cli"] != "token" || m.HTTPRoutes["GET /open"] != "public" {
		t.Fatal("invalid mount permissions")
	}
	for _, tag := range m.Meta.DefaultTags {
		if tag.Name == "System" {
			t.Fatal("admin-only default")
		}
	}
	for _, scopes := range [][]string{nil, {"http.mount"}, {"http.mount.public"}} {
		manifest := wickplugin.Manifest{Module: m, HostScopes: scopes}
		if manifest.ValidateHostAccess() == nil {
			t.Fatalf("accepted incomplete mount scopes %v", scopes)
		}
	}
	wickplugin.DeclareHostAccess([]string{wickplugin.ScopeHostHTTPMount, wickplugin.ScopeHostHTTPMountPublic}, nil)
	t.Cleanup(func() { wickplugin.DeclareHostAccess(nil, nil) })
	if _, err := wickplugin.BuildSelfManifest(m, ""); err != nil {
		t.Fatal(err)
	}
	guest := connector.NewCtx(t.Context(), "instance", nil, nil, nil, nil, nil)
	if _, err := createOp(guest); err == nil {
		t.Fatal("missing owner accepted")
	}
}

func TestPersistentExchange(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(wickplugin.EnvDataDir, dir)
	t.Setenv("WICK_CONNECTOR_BASE", "https://share.example/c/secure_exchange")
	// Reset the worker cache to isolate repeated invocations of this test.
	previous := local
	t.Cleanup(func() { local = previous })
	web, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	local = func() (*Service, error) { return worker, nil }
	for _, s := range []*Service{web, worker} {
		pool, err := s.db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pool.Close() })
	}
	c := connector.NewCtx(t.Context(), "instance", nil, map[string]string{"direction": "to_browser", "ttl": "7d"}, nil, nil, nil)
	c.SetCallerUserID("owner")
	result, err := createOp(c)
	if err != nil {
		t.Fatal(err)
	}
	rec := result.(Receipt)
	if !strings.HasPrefix(rec.Link, "https://share.example/c/secure_exchange/open#"+rec.ID+".") || !rec.Once || rec.Transfer == nil {
		t.Fatal("incorrect receipt")
	}
	if _, _, ok := web.find(t.Context(), rec.ID, "owner", ""); !ok {
		t.Fatal("web process cannot open receipt")
	}
	c = connector.NewCtx(t.Context(), "instance", nil, map[string]string{"id": rec.ID}, nil, nil, nil)
	c.SetCallerUserID("other")
	if _, err := statusOp(c); err == nil {
		t.Fatal("cross-account status")
	}
	c.SetCallerUserID("owner")
	if _, err := statusOp(c); err != nil {
		t.Fatal(err)
	}
}

func TestWickLogin(t *testing.T) {
	var challenge string
	wick := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/register":
			_, _ = w.Write([]byte(`{"client_id":"test"}`))
		case "/oauth/token":
			hash := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(hash[:]) != challenge || r.FormValue("code") != "code" {
				w.WriteHeader(403)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"demo"}`))
		case "/mcp":
			if r.Header.Get("Authorization") != "Bearer demo" {
				w.WriteHeader(401)
				return
			}
			var req struct{ Params struct{ Name string } }
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Params.Name != "wick_me" {
				w.WriteHeader(400)
				return
			}
			_, _ = w.Write([]byte(`{"result":{"content":[{"text":"{\"authenticated\":true,\"approved\":true,\"user_id\":\"u1\"}"}]}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer wick.Close()
	a, err := newLogin(t.TempDir(), "https://share.example", wick.URL)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.register(mux)
	id := random()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/exchange/login?id="+id, nil))
	next, err := w.Result().Location()
	if err != nil {
		t.Fatal(err)
	}
	challenge = next.Query().Get("code_challenge")
	if challenge == "" || strings.Contains(next.String(), id) {
		t.Fatal("bad authorization request")
	}
	loginCookie := w.Result().Cookies()[0]
	callback := func(state string) *http.Response {
		r := httptest.NewRequest("GET", "/exchange/callback?code=code&state="+state, nil)
		r.AddCookie(loginCookie)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, r)
		return out.Result()
	}
	if callback("invalid").StatusCode != 403 {
		t.Fatal("accepted mismatched state")
	}
	res := callback(next.Query().Get("state"))
	if res.StatusCode != 303 || res.Header.Get("Location") != "/exchange/#"+id {
		t.Fatal("lost receipt", res.StatusCode)
	}
	req := httptest.NewRequest("POST", "/exchange/browser", nil)
	for _, c := range res.Cookies() {
		if c.Name == signedIn {
			if !c.Secure || !c.HttpOnly {
				t.Fatal("insecure cookie")
			}
			req.AddCookie(c)
		}
	}
	if a.session(req) != "u1" || a.terminal(req) != "" {
		t.Fatal("browser and CLI auth confused")
	}
	req.Header.Set("Authorization", "Bearer demo")
	if a.terminal(req) != "u1" {
		t.Fatal("missing CLI identity")
	}
}
