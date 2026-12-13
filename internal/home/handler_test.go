package home

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yogasw/wick/internal/pkg/ui"
)

func TestRootRedirect_RedirectsRootToAgents(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	h.RootRedirect(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("GET / status = %d, want %d", rec.Code, http.StatusFound)
	}
	if loc := rec.Header().Get("Location"); loc != "/tools/agents/" {
		t.Fatalf("GET / Location = %q, want %q", loc, "/tools/agents/")
	}
}

func TestRootRedirect_NotFoundForOtherPaths(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/bogus", nil)
	rec := httptest.NewRecorder()

	h.RootRedirect(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /bogus status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}

func TestRootRedirect_ClassicSkipsAppHome(t *testing.T) {
	called := false
	h := (&Handler{}).SetAppHome(func(http.ResponseWriter, *http.Request, ui.Theme) bool { called = true; return true })
	req := httptest.NewRequest(http.MethodGet, "/?classic=1", nil)
	rec := httptest.NewRecorder()
	h.RootRedirect(rec, req)
	if called || rec.Code != http.StatusFound {
		t.Fatalf("classic must redirect to the agents UI: called=%v code=%d", called, rec.Code)
	}
}
