package plugin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

type nativeViewTransport func(*http.Request) (*http.Response, error)

func (f nativeViewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNativeAdminViewHost(t *testing.T) {
	host := NewHost(nil, t.TempDir())
	host.SessionUser = func(r *http.Request) *User {
		switch r.Header.Get("Cookie") {
		case "session=admin":
			return &User{ID: "admin", Admin: true}
		case "session=user":
			return &User{ID: "user"}
		}
		return nil
	}
	host.RequireAdminStepUp = func(w http.ResponseWriter, r *http.Request, gate string) bool {
		if r.Header.Get("X-Test-Unlocked") != "yes" {
			http.Error(w, "locked", 428)
			return false
		}
		return gate == "plugin:example"
	}
	sm := wickplugin.ServiceModule{
		Meta:      wickplugin.ToolMeta{Name: "Example"},
		AdminPage: "/settings",
		Routes:    []wickplugin.ServiceRoute{{Prefix: "/settings", Auth: wickplugin.AuthAdmin}, {Prefix: "/settings/public", Auth: wickplugin.AuthPublic}},
	}
	svc := host.Add("example", "1", sm, "not spawned")
	svc.Sup.status.State = StateRunning
	doc := wickplugin.AdminPageView{Description: "native data", Sections: []wickplugin.AdminPageSection{{Title: "Configuration", Form: &wickplugin.AdminPageForm{Action: "/settings/save", Submit: "Save", Fields: []wickplugin.AdminPageField{{Name: "ticket", Label: "Ticket", Type: "password", Required: true}}}}}}
	served, rendered := 0, 0
	svc.Sup.rt = nativeViewTransport(func(r *http.Request) (*http.Response, error) {
		served++
		headers := make(http.Header)
		if r.URL.Path == "/settings/public" {
			if got := r.Header.Get(wickplugin.HeaderAdminPageView); got != "" || r.Header.Get(wickplugin.HeaderAdminPageProgress) != "" {
				t.Fatalf("public spoof passed: %q", got)
			}
			return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader("public"))}, nil
		}
		if r.Header.Get(wickplugin.HeaderAdminPageView) != "1" || r.Header.Get(wickplugin.HeaderAdminPageProgress) != "1" {
			t.Fatal("missing native capability")
		}
		headers.Set("Content-Type", wickplugin.AdminPageContentType)
		raw, _ := json.Marshal(doc)
		return &http.Response{StatusCode: 409, Header: headers, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})
	host.RenderAdminPage = func(r *http.Request, s *Service, d wickplugin.AdminPageView) ([]byte, error) {
		rendered++
		if s.Key != "example" || d.Description != "native data" {
			t.Fatal("wrong document")
		}
		return []byte("<html>native admin navigation</html>"), nil
	}
	call := func(method, path, cookie string, unlocked bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Cookie", cookie)
		r.Header.Set(wickplugin.HeaderAdminPageView, "spoof")
		r.Header.Set(wickplugin.HeaderAdminPageProgress, "spoof")
		if unlocked {
			r.Header.Set("X-Test-Unlocked", "yes")
		}
		w := httptest.NewRecorder()
		host.ServeHTTP(w, r)
		return w
	}
	for _, x := range []struct {
		cookie string
		unlock bool
		status int
	}{{"", false, 401}, {"session=user", true, 403}, {"session=admin", false, 428}} {
		w := call("GET", "/x/example/settings", x.cookie, x.unlock)
		if w.Code != x.status {
			t.Fatalf("auth %q got %d want %d", x.cookie, w.Code, x.status)
		}
	}
	if served != 0 || rendered != 0 {
		t.Fatal("unverified request reached plugin")
	}
	w := call("POST", "/x/example/settings/save", "session=admin", true)
	if w.Code != 409 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Referrer-Policy") != "same-origin" || !strings.Contains(w.Body.String(), "native admin navigation") {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	if served != 1 || rendered != 1 {
		t.Fatal(served, rendered)
	}
	w = call("GET", "/x/example/settings/public", "", false)
	if w.Body.String() != "public" || rendered != 1 {
		t.Fatal(w.Body.String(), rendered)
	}
	for _, action := range []string{"https://evil.example", "/settings/../other", "/settings/public", "/settings/save?x=1", "/settings/%2e%2e"} {
		doc.Sections[0].Form.Action = action
		if validNativePage(svc, doc) {
			t.Fatalf("unsafe form route accepted: %s", action)
		}
	}
	doc.Sections[0].Form.Action = "/settings/save"
	doc.Sections[0].Form.Fields[0].Value = "secret"
	if validNativePage(svc, doc) {
		t.Fatal("secret prefill allowed")
	}
}

func TestNativeProgressRejectsInvalidBounds(t *testing.T) {
	s := &Service{}
	doc := wickplugin.AdminPageView{Sections: []wickplugin.AdminPageSection{{Title: "Backup", Progress: &wickplugin.AdminPageProgress{Label: "Backup", Known: true, Value: 1, Total: 3}}}}
	if !validNativePage(s, doc) {
		t.Fatal("valid native progress rejected")
	}
	doc.Sections[0].Progress.Value = 4
	if validNativePage(s, doc) {
		t.Fatal("overrun progress accepted")
	}
	doc.Sections[0].Progress.Value = 1
	doc.Sections[0].Progress.Known = false
	if validNativePage(s, doc) {
		t.Fatal("unknown progress claimed bytes")
	}
}
