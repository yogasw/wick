package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/services/plugin/hostapi"
	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

type mountFixture struct {
	wickplugin.GRPCConn
	installed, enabled, visible, disabled bool
	version                               string
}

func (f *mountFixture) Module(string) (connector.Module, bool) {
	return connector.Module{Meta: connector.Meta{Fixed: true}, HTTPRoutes: map[string]string{"GET /page": "session", "GET /open": "public", "POST /cli": "token"}}, f.installed
}
func (f *mountFixture) TypeEnabled(string) bool         { return true }
func (f *mountFixture) EnabledErr(string) (bool, error) { return f.enabled, nil }
func (f *mountFixture) ListByKey(context.Context, string) ([]entity.Connector, error) {
	return []entity.Connector{{Disabled: f.disabled}}, nil
}
func (f *mountFixture) IsVisibleTo(context.Context, string, string, []string, bool) (bool, error) {
	return f.visible, nil
}
func (f *mountFixture) ForwardHTTP(w http.ResponseWriter, r *http.Request, path, auth, uid string) {
	_, _ = w.Write([]byte(f.version + uid))
}
func TestConnectorRemount(t *testing.T) {
	f := &mountFixture{enabled: true, visible: true, version: "v1"}
	perms := hostapi.NewPermissions(hostapi.NewMemoryPermissionStore())
	dir := hostapi.NewManifestDirectory(func(kind string) ([]wickplugin.Manifest, error) {
		if kind != wickplugin.KindConnector {
			return nil, nil
		}
		m, _ := f.Module("demo")
		m.Meta.Key = "demo"
		return []wickplugin.Manifest{{Module: m, HostScopes: []string{"http.mount", "http.mount.public"}}}, nil
	})
	dir.Reload(t.Context())
	host := &hostAPI{admin: &hostapi.Admin{Plugins: dir, Perms: perms}}
	grant := func(scope string, allowed bool) {
		t.Helper()
		if err := perms.Set(t.Context(), "demo", scope, "", allowed, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/c/{key}/", connectorHTTP(f, f, func(string) (*connplugin.Lease, error) { worker := *f; return &connplugin.Lease{Conn: &worker}, nil }, func(h http.Handler) http.Handler { return h }, func(context.Context, string) []string { return nil }, host.allowConnectorHTTP))
	check := func(path string, code int, body string) {
		t.Helper()
		method := "GET"
		if path == "cli" {
			method = "POST"
		}
		r := httptest.NewRequest(method, "/c/demo/"+path, nil)
		r = r.WithContext(login.WithUser(r.Context(), &entity.User{ID: "alice", Approved: true}, nil))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != code || code == 200 && w.Body.String() != body {
			t.Fatalf("%s: %d %q", path, w.Code, w.Body.String())
		}
	}
	check("page", 404, "")
	f.installed = true
	check("page", 403, "")
	grant("http.mount", true)
	check("page", 403, "")
	approve := func(scope, item string) {
		t.Helper()
		if err := perms.Set(t.Context(), "demo", scope, item, true, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	approve("http.mount", "GET /page")
	check("cli", 403, "")
	approve("http.mount", "POST /cli")
	check("page", 200, "v1alice")
	check("open", 403, "")
	grant("http.mount.public", true)
	check("open", 403, "")
	approve("http.mount.public", "GET /open")
	check("cli", 401, "")
	check("unknown", 404, "")
	f.visible = false
	check("page", 403, "")
	check("open", 200, "v1")
	f.visible = true
	f.enabled = false
	check("open", 404, "")
	f.enabled = true
	f.version = "v2"
	check("page", 200, "v2alice")
	f.disabled = true
	check("page", 404, "")
	f.disabled = false
	f.installed = false
	check("page", 404, "")
	f.installed = true
	f.version = "v3"
	check("page", 200, "v3alice")
	check("open", 200, "v3")
	grant("http.mount.public", false)
	check("open", 403, "")
	check("page", 200, "v3alice")
	grant("http.mount.public", true)
	grant("http.mount", false)
	check("open", 403, "")
	check("page", 403, "")
}

type streamMountFixture struct {
	mountFixture
	streamEnabled  bool
	streamCalls    int
	rowID          string
	replacedDenied bool
}

func (f *streamMountFixture) Module(string) (connector.Module, bool) {
	m, ok := f.mountFixture.Module("demo")
	m.HTTPRoutes["POST /relay"] = "public"
	if f.streamEnabled {
		m.HTTPStreamRoutes = []string{"POST /relay"}
	}
	return m, ok
}
func (f *streamMountFixture) ListByKey(context.Context, string) ([]entity.Connector, error) {
	return []entity.Connector{{ID: f.rowID, Disabled: f.disabled}}, nil
}
func (f *streamMountFixture) ForwardHTTPStream(w http.ResponseWriter, r *http.Request, path, auth string, current func(context.Context) bool) {
	f.streamCalls++
	if path != "/relay" || auth != "public" || !current(r.Context()) {
		w.WriteHeader(403)
		return
	}
	_, _ = w.Write([]byte("stream"))
	f.rowID = "replacement"
	f.replacedDenied = !current(r.Context())
}
func TestConnectorStreamExactMount(t *testing.T) {
	f := &streamMountFixture{mountFixture: mountFixture{enabled: true, installed: true, visible: true, version: "unary"}, rowID: "original"}
	allowed := false
	mux := http.NewServeMux()
	mux.Handle("/c/{key}/", connectorHTTP(f, f, func(string) (*connplugin.Lease, error) {
		return &connplugin.Lease{Conn: f}, nil
	}, func(h http.Handler) http.Handler { return h }, func(context.Context, string) []string { return nil },
		func(_ context.Context, _ string, route string, public bool) bool {
			return allowed && route == "POST /relay" && public
		}))
	check := func(header string, code int, want string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/c/demo/relay", nil)
		if header != "" {
			r.Header.Set(wickplugin.HTTPStreamHeader, header)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != code || w.Body.String() != want {
			t.Fatalf("got %d %q", w.Code, w.Body.String())
		}
	}
	check("1", 403, "")
	allowed = true
	check("1", 403, "") // no manifest declaration
	f.streamEnabled = true
	check("wrong", 403, "")
	check("", 200, "unary")
	check("1", 200, "stream")
	allowed = false
	check("1", 403, "")
	if !f.replacedDenied {
		t.Fatal("replacement connector instance retained original stream authorization")
	}
	if f.streamCalls != 1 {
		t.Fatalf("stream invoked %d times", f.streamCalls)
	}
}

type duplexMountFixture struct {
	streamMountFixture
	duplexEnabled bool
	duplexCalls   int
}

func (f *duplexMountFixture) Module(string) (connector.Module, bool) {
	m, ok := f.streamMountFixture.Module("demo")
	m.HTTPRoutes["GET /relay"] = "public"
	if f.duplexEnabled {
		m.HTTPDuplexRoutes = []string{"GET /relay"}
	}
	return m, ok
}
func (f *duplexMountFixture) ForwardHTTPDuplex(w http.ResponseWriter, r *http.Request, path, auth string, current func(context.Context) bool) {
	f.duplexCalls++
	if path != "/relay" || auth != "public" || !current(r.Context()) {
		w.WriteHeader(403)
		return
	}
	_, _ = w.Write([]byte("duplex"))
	f.rowID = "replacement"
	f.replacedDenied = !current(r.Context())
}
func TestConnectorDuplexExactMount(t *testing.T) {
	f := &duplexMountFixture{streamMountFixture: streamMountFixture{mountFixture: mountFixture{enabled: true, installed: true, visible: true, version: "unary"}, rowID: "original"}}
	allowed := false
	mux := http.NewServeMux()
	mux.Handle("/c/{key}/", connectorHTTP(f, f, func(string) (*connplugin.Lease, error) { return &connplugin.Lease{Conn: f}, nil }, func(h http.Handler) http.Handler { return h }, func(context.Context, string) []string { return nil }, func(_ context.Context, _ string, route string, public bool) bool {
		return allowed && route == "GET /relay" && public
	}))
	check := func(code int, want string) {
		t.Helper()
		r := httptest.NewRequest("GET", "/c/demo/relay", nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != code || w.Body.String() != want {
			t.Fatalf("got %d %q", w.Code, w.Body.String())
		}
	}
	check(403, "")
	allowed = true
	check(200, "unary")
	f.duplexEnabled = true
	check(200, "duplex")
	if !f.replacedDenied || f.duplexCalls != 1 {
		t.Fatal("duplex mount escaped exact row binding")
	}
	allowed = false
	check(403, "")
}
