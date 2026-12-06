package plugin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestStandaloneQuickProfile(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, root)
	}
	args := []string{"--mcp", "--public-url=https://example.com/mcp"}
	opts, err := parseMCPOptions(args)
	if err != nil || !isStandaloneMCP(args) || !opts.quick {
		t.Fatalf("quick mode: %v", err)
	}
	p, path, err := loadStandaloneProfile("test_connector", opts)
	if err != nil || p.Port != 8765 || p.ClientID != "chatgpt-local" || len(p.ClientSecret) < 32 || p.PublicURL != opts.oauth.publicURL {
		t.Fatalf("invalid profile defaults: %v", err)
	}
	again, next, err := loadStandaloneProfile("test_connector", mcpOptions{})
	if err != nil || path != next || p != again {
		t.Fatalf("restart changed profile: %v", err)
	}
}

func TestOAuthBaseURL(t *testing.T) {
	for _, raw := range []string{"https://example.com", "https://example.com/", "https://example.com/mcp"} {
		opts := oauthOptions{publicURL: raw, clientID: "test", redirectURI: chatGPTRedirect, statePath: filepath.Join(t.TempDir(), "state.json")}
		s, err := newStandaloneOAuth(opts, "0123456789abcdef0123456789abcdef", "test_connector", io.Discard)
		if err != nil || s.opts.publicURL != "https://example.com/mcp" {
			t.Fatalf("base URL %q: %v", raw, err)
		}
	}
}

func TestStandaloneOAuthHeaderAlternative(t *testing.T) {
	s := &standaloneOAuth{headerDigest: tokenDigest("test-header")}
	h := s.handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, tc := range []struct {
		values []string
		want   int
	}{
		{nil, 401}, {[]string{"Bearer wrong"}, 401}, {[]string{"Bearer test-header", "Bearer test-header"}, 401}, {[]string{"Bearer test-header"}, 204},
	} {
		req := httptest.NewRequest("GET", "/mcp", nil)
		for _, v := range tc.values {
			req.Header.Add("Authorization", v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("got %d, want %d", w.Code, tc.want)
		}
	}
}
