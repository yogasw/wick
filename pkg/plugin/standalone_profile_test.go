package plugin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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
	if err != nil || p.Port != 8765 || p.ClientID != "" || p.ClientSecret != "" || p.BaseURL != opts.oauth.publicURL {
		t.Fatalf("invalid profile defaults: %v", err)
	}
	again, next, err := loadStandaloneProfile("test_connector", mcpOptions{})
	if err != nil || path != next || !reflect.DeepEqual(p, again) {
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
	s := &standaloneOAuth{headerDigest: tokenDigest("test-header"), standaloneOAuthState: &standaloneOAuthState{}}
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

func TestStandaloneNamedProfilePort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.json")
	opts, err := parseMCPOptions([]string{"--mcp", "--config", path, "--port=9000"})
	if err != nil {
		t.Fatal(err)
	}
	p, actual, err := loadStandaloneProfile("test_connector", opts)
	if err != nil || actual != path || p.Port != 8765 || opts.port != 9000 {
		t.Fatalf("profile port must stay at its default when the run uses an override: %v", err)
	}
}

func TestStandaloneProfileLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.lock")
	first, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := tryStandaloneLock(first); err != nil {
		t.Fatal(err)
	}
	if err := tryStandaloneLock(second); err == nil {
		t.Fatal("second lock acquired")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tryStandaloneLock(second); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneProfileSavesBaseURLAndMigratesCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	opts, err := parseMCPOptions([]string{"--mcp", "--config", path, "--base-url", "https://example.com", "--oauth", "--port", "9000"})
	if err != nil {
		t.Fatal(err)
	}
	original := standaloneProfile{Port: 8765, ClientID: "chatgpt-local", ClientSecret: "0123456789abcdef0123456789abcdef"}
	p, secret, err := prepareMCPProfile(path, opts, original)
	if err != nil || p.Port != 8765 || p.BaseURL != "https://example.com" || p.Auth != "oauth" || p.ClientID != "" || p.ClientSecret != "" || secret != original.ClientSecret {
		t.Fatalf("profile migration failed: %v", err)
	}
	if err := writeMCPProfileFile(path, p); err != nil {
		t.Fatal(err)
	}
	saved, err := readStandaloneProfile(path)
	if err != nil || !reflect.DeepEqual(saved, p) {
		t.Fatalf("profile did not persist: %v", err)
	}
}
