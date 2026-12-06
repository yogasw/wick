package plugin

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	t.Run("configured client", func(t *testing.T) { testStandaloneOAuthFlow(t, false, chatGPTRedirect) })
	t.Run("dynamic registration and terminal approval", func(t *testing.T) { testStandaloneOAuthFlow(t, true, chatGPTRedirect) })
	t.Run("Wick callback", func(t *testing.T) {
		testStandaloneOAuthFlow(t, true, "https://wick.example.com/manager/connectors/custom/mcp-servers/oauth/callback")
	})
	t.Run("OpenCode loopback callback", func(t *testing.T) { testStandaloneOAuthFlow(t, true, "http://127.0.0.1:52817/callback") })
	t.Run("Claude Code loopback callback", func(t *testing.T) { testStandaloneOAuthFlow(t, true, "http://localhost:52818/callback") })
}

func testStandaloneOAuthFlow(t *testing.T, dynamic bool, callbackURI string) {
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
		if path == "/oauth/approve" {
			r.Header.Set("Origin", "https://mcp.example.com")
		}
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

	clientID, clientSecret := opts.clientID, secret
	if dynamic {
		register := func(uri string) *httptest.ResponseRecorder {
			body, _ := json.Marshal(map[string]any{"redirect_uris": []string{uri}, "token_endpoint_auth_method": "none"})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(string(body))))
			return w
		}
		status(register("http://other.example/callback"), http.StatusBadRequest)
		status(register(opts.redirectURI), http.StatusCreated)
		w := register(callbackURI)
		status(w, http.StatusCreated)
		var result struct {
			ClientID string `json:"client_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		clientID, clientSecret = result.ClientID, ""
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {callbackURI},
		"state": {"test-state"}, "resource": {opts.publicURL}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}
	if callbackURI != opts.redirectURI {
		query.Set("redirect_uri", opts.redirectURI)
		status(request(http.MethodGet, "/oauth/authorize?"+query.Encode(), "", nil), http.StatusBadRequest)
		query.Set("redirect_uri", callbackURI)
	}
	status(request(http.MethodGet, "/oauth/authorize?"+query.Encode(), "", nil), http.StatusOK)
	p := slices.Collect(maps.Values(server.pending))[0]
	pending := "/oauth/pending?ticket=" + p.ticket
	status(request(http.MethodGet, pending, "", nil), http.StatusOK)
	if err := server.command([]string{"allow", "incorrect"}); err == nil {
		t.Fatal("accepted wrong pairing code")
	}
	if err := server.command([]string{"allow", p.pairing}); err != nil {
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
		"client_id": {clientID}, "client_secret": {clientSecret}, "redirect_uri": {callbackURI},
		"code_verifier": {strings.Repeat("x", 43)}, "resource": {opts.publicURL},
	}
	status(request(http.MethodPost, "/oauth/token", "", form), http.StatusBadRequest)
	form.Set("code_verifier", verifier)
	if callbackURI != opts.redirectURI {
		form.Set("redirect_uri", opts.redirectURI)
		status(request(http.MethodPost, "/oauth/token", "", form), http.StatusBadRequest)
		form.Set("redirect_uri", callbackURI)
	}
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
		"client_id": {clientID}, "client_secret": {clientSecret},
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

func TestStandaloneOAuthRevokesOnlySelectedClient(t *testing.T) {
	opts := oauthOptions{publicURL: "https://example.com", clientID: "legacy", redirectURI: chatGPTRedirect, statePath: filepath.Join(t.TempDir(), "grants.json")}
	server, err := newStandaloneOAuth(opts, strings.Repeat("s", 48), "test_connector", &strings.Builder{})
	if err != nil {
		t.Fatal(err)
	}
	grants := map[string]oauthGrant{}
	for _, id := range []string{"one", "two"} {
		grants[id] = oauthGrant{ClientID: id, Binding: server.binding, Access: tokenDigest(id), Refresh: tokenDigest("refresh-" + id), Expires: time.Now().Add(time.Hour)}
	}
	if err := server.saveGrants(grants); err != nil {
		t.Fatal(err)
	}
	reloaded, err := newStandaloneOAuth(opts, strings.Repeat("s", 48), "test_connector", &strings.Builder{})
	if err != nil {
		t.Fatal(err)
	}
	handler := reloaded.handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	check := func(id string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Header.Set("Authorization", "Bearer "+id)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("client %s got %d, want %d", id, w.Code, want)
		}
	}
	check("one", http.StatusNoContent)
	check("two", http.StatusNoContent)
	if err := reloaded.command([]string{"revoke", "one"}); err != nil {
		t.Fatal(err)
	}
	check("one", http.StatusUnauthorized)
	check("two", http.StatusNoContent)
	if clients := reloaded.approvedClients(); len(clients) != 1 || clients[0].ClientID != "two" || clients[0].Callback != chatGPTRedirect {
		t.Fatalf("approved clients: %+v", clients)
	}
}

func TestStandaloneOAuthYesNo(t *testing.T) {
	s := &standaloneOAuth{standaloneOAuthState: &standaloneOAuthState{}}
	if err := s.command([]string{"y"}); err == nil {
		t.Fatal("approved without a pending request")
	}
	s.pending = map[string]*oauthRequest{"a": {expires: time.Now().Add(-time.Second)}}
	if err := s.command([]string{"Y"}); err == nil {
		t.Fatal("approved expired request")
	}
	for reply, want := range map[string]string{"Y": "allow", "n": "deny"} {
		p := &oauthRequest{expires: time.Now().Add(time.Minute)}
		s.pending["a"] = p
		if err := s.command([]string{reply}); err != nil || p.decision != want {
			t.Fatalf("%s: decision %q, error %v", reply, p.decision, err)
		}
	}
	if err := s.command([]string{"y"}); err == nil {
		t.Fatal("changed an existing decision")
	}
	a, b := &oauthRequest{pairing: "A", expires: time.Now().Add(time.Minute)}, &oauthRequest{pairing: "B", expires: time.Now().Add(time.Minute)}
	s.pending = map[string]*oauthRequest{"a": a, "b": b}
	s.terminal = &strings.Builder{}
	if err := s.command([]string{"y"}); err == nil {
		t.Fatal("approved ambiguous request")
	}
	if err := s.command([]string{"later"}); err != nil || a.decision != "" || b.decision != "" {
		t.Fatal("later changed requests", err)
	}
	if err := s.command([]string{"allow", "b"}); err != nil || b.decision != "allow" || a.decision != "" {
		t.Fatal("wrong request selected", err)
	}
	if err := s.command([]string{"n"}); err != nil || a.decision != "deny" {
		t.Fatal("did not deny the remaining request", err)
	}
}

func TestStandaloneOAuthRedirectWhitelist(t *testing.T) {
	const allowed = "http://[::1]:52817/callback"
	s := &standaloneOAuth{opts: oauthOptions{redirectWhitelist: []string{allowed}}}
	for _, redirect := range []string{chatGPTRedirect, "http://[::1]:52818/callback", "http://localhost.evil.test:1234/callback", "https://other.example/callback"} {
		if s.allowedRedirect(redirect) {
			t.Fatalf("accepted unlisted redirect %s", redirect)
		}
	}
	if !s.allowedRedirect(allowed) {
		t.Fatal("rejected explicit loopback callback")
	}
	s.opts.redirectWhitelist = nil
	if !s.allowedRedirect(chatGPTRedirect) || !s.allowedRedirect(allowed) || s.allowedRedirect("http://127.0.0.1/callback") {
		t.Fatal("unexpected default callback policy")
	}
}
