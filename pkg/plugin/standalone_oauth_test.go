package plugin

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandaloneOAuthAuthFlag(t *testing.T) {
	o, err := parseMCPOptions([]string{"--port", "8765", "--auth=oauth", "--public-url", "https://mcp.example.com/mcp"})
	if err != nil || o.auth != "oauth" || o.oauth.redirectURI != chatGPTRedirect {
		t.Fatalf("options: %#v, error: %v", o, err)
	}
	if _, err := parseMCPOptions([]string{"--port", "8765", "--auth", "--public-url", "https://mcp.example.com/mcp"}); err == nil {
		t.Fatal("OAuth settings accepted in bearer mode")
	}
}

func TestStandaloneOAuthApprovalRefreshAndRevoke(t *testing.T) {
	opts := oauthOptions{
		publicURL: "https://mcp.example.com/mcp", clientID: "chatgpt-test",
		redirectURI: chatGPTRedirect, statePath: filepath.Join(t.TempDir(), "grant.json"),
	}
	secret := strings.Repeat("s", 48)
	start := func() (*standaloneOAuth, http.Handler) {
		t.Helper()
		server, err := newStandaloneOAuth(opts, secret, "test_connector", &strings.Builder{})
		if err != nil {
			t.Fatal(err)
		}
		return server, server.handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
	}
	server, handler := start()
	request := func(method, path, bearer string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	status := func(w *httptest.ResponseRecorder, want int) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("HTTP status %d, expected %d: %s", w.Code, want, w.Body.String())
		}
	}

	unauthorized := request(http.MethodPost, "/mcp", "", nil)
	status(unauthorized, http.StatusUnauthorized)
	if !strings.Contains(unauthorized.Header().Get("WWW-Authenticate"), "resource_metadata=") {
		t.Fatal("missing OAuth discovery challenge")
	}
	status(request(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", "", nil), http.StatusOK)
	status(request(http.MethodGet, "/.well-known/oauth-authorization-server", "", nil), http.StatusOK)

	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"response_type": {"code"}, "client_id": {opts.clientID}, "redirect_uri": {opts.redirectURI},
		"state": {"test-state"}, "resource": {opts.publicURL}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}
	status(request(http.MethodGet, "/oauth/authorize?"+query.Encode(), "", nil), http.StatusOK)
	pending := "/oauth/pending?ticket=" + server.pending.ticket
	status(request(http.MethodGet, pending, "", nil), http.StatusOK)
	if err := server.command([]string{"allow", "incorrect"}); err == nil {
		t.Fatal("accepted wrong pairing code")
	}
	if err := server.command([]string{"allow", server.pending.pairing}); err != nil {
		t.Fatal(err)
	}
	callback := request(http.MethodGet, pending, "", nil)
	status(callback, http.StatusSeeOther)
	redirect, err := url.Parse(callback.Header().Get("Location"))
	if err != nil || redirect.Query().Get("state") != "test-state" ||
		redirect.Query().Get("iss") != "https://mcp.example.com" || redirect.Query().Get("code") == "" {
		t.Fatalf("unexpected callback: %v, %v", redirect, err)
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {redirect.Query().Get("code")},
		"client_id": {opts.clientID}, "client_secret": {secret}, "redirect_uri": {opts.redirectURI},
		"code_verifier": {strings.Repeat("x", 43)}, "resource": {opts.publicURL},
	}
	status(request(http.MethodPost, "/oauth/token", "", form), http.StatusBadRequest)
	form.Set("code_verifier", verifier)
	first := request(http.MethodPost, "/oauth/token", "", form)
	status(first, http.StatusOK)
	var tokens map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &tokens); err != nil {
		t.Fatal(err)
	}
	status(request(http.MethodPost, "/mcp", tokens["access_token"].(string), nil), http.StatusNoContent)
	status(request(http.MethodPost, "/oauth/token", "", form), http.StatusBadRequest)

	server, handler = start()
	refresh := url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {tokens["refresh_token"].(string)},
		"client_id": {opts.clientID}, "client_secret": {secret},
	}
	second := request(http.MethodPost, "/oauth/token", "", refresh)
	status(second, http.StatusOK)
	status(request(http.MethodPost, "/oauth/token", "", refresh), http.StatusBadRequest)
	if err := json.Unmarshal(second.Body.Bytes(), &tokens); err != nil {
		t.Fatal(err)
	}

	if err := server.command([]string{"revoke"}); err != nil {
		t.Fatal(err)
	}
	status(request(http.MethodPost, "/mcp", tokens["access_token"].(string), nil), http.StatusUnauthorized)
	_, handler = start()
	refresh.Set("refresh_token", tokens["refresh_token"].(string))
	status(request(http.MethodPost, "/oauth/token", "", refresh), http.StatusBadRequest)
}
