package plugin

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	oauthClientSecretEnv = "WICK_PLUGIN_MCP_OAUTH_CLIENT_SECRET"
	chatGPTRedirect      = "https://chatgpt.com/connector_platform_oauth_redirect"
	pendingLifetime      = 5 * time.Minute
	accessLifetime       = time.Hour
)

var (
	pkceChallenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	pkceVerifier  = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
)

type standaloneAuthMode string

func (m *standaloneAuthMode) IsBoolFlag() bool { return true }
func (m *standaloneAuthMode) String() string   { return string(*m) }
func (m *standaloneAuthMode) Set(value string) error {
	if value == "oauth" {
		*m = "oauth"
		return nil
	}
	on, err := strconv.ParseBool(value)
	if err != nil {
		return errors.New("--auth accepts a boolean or oauth")
	}
	*m = ""
	if on {
		*m = "bearer"
	}
	return nil
}

type oauthOptions struct {
	route       string
	publicURL   string
	clientID    string
	redirectURI string
	statePath   string
}

// oauthGrant stores only token digests. The refresh grant survives restarts
// until the local operator revokes it or approves a replacement connection.
type oauthGrant struct {
	ClientID string
	Binding  string
	Access   string
	Refresh  string
	Expires  time.Time
}

type oauthRequest struct {
	clientID   string
	ticket     string
	pairing    string
	state      string
	challenge  string
	codeDigest string
	expires    time.Time
	decision   string
}

type standaloneOAuth struct {
	headerName         string
	opts               oauthOptions
	issuer             string
	headerDigest       string
	clientSecretDigest string
	binding            string
	registrationKey    string
	terminal           io.Writer

	mu      sync.Mutex
	pending *oauthRequest
	grant   oauthGrant
}

func newStandaloneOAuth(opts oauthOptions, secret, pluginKey string, terminal io.Writer) (*standaloneOAuth, error) {
	if opts.route == "" {
		opts.route = "/mcp"
	}
	resource, err := parseOAuthHTTPS(opts.publicURL)
	if err == nil && (resource.Path == "" || resource.Path == "/") {
		resource.Path = opts.route
	}
	if err != nil || resource.Path != opts.route || resource.RawPath != "" || resource.RawQuery != "" {
		return nil, errors.New("--base-url must be an HTTPS base URL or MCP endpoint")
	}
	opts.publicURL = resource.String()
	if _, err := parseOAuthHTTPS(opts.redirectURI); err != nil {
		return nil, errors.New("--oauth-redirect-uri must be an exact HTTPS callback URL")
	}
	if strings.TrimSpace(opts.clientID) == "" || len(opts.clientID) > 128 || len(secret) < 32 {
		return nil, fmt.Errorf("OAuth requires --oauth-client-id and %s (at least 32 characters)", oauthClientSecretEnv)
	}
	issuer := resource.Scheme + "://" + resource.Host
	binding := tokenDigest(strings.Join([]string{pluginKey, opts.publicURL, opts.clientID, opts.redirectURI, secret}, "\x00"))
	if opts.statePath == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		key := tokenDigest(pluginKey + "\x00" + opts.publicURL)
		opts.statePath = filepath.Join(root, "wick", "mcp-oauth", key+".json")
	}
	s := &standaloneOAuth{opts: opts, issuer: issuer, clientSecretDigest: tokenDigest(secret), binding: binding, registrationKey: tokenDigest("registration\x00" + binding + "\x00" + secret), terminal: terminal}
	if err := s.loadGrant(); err != nil {
		return nil, err
	}
	return s, nil
}

func parseOAuthHTTPS(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New("invalid HTTPS URL")
	}
	return u, nil
}

func tokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func matchesToken(token, digest string) bool {
	return subtle.ConstantTimeCompare([]byte(tokenDigest(token)), []byte(digest)) == 1
}

func (s *standaloneOAuth) loadGrant() error {
	f, err := os.Open(s.opts.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read OAuth grant: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return errors.New("invalid OAuth grant file")
	}
	var grant oauthGrant
	if err := json.NewDecoder(io.LimitReader(f, 4096)).Decode(&grant); err != nil {
		return fmt.Errorf("decode OAuth grant: %w", err)
	}
	if grant.Binding == s.binding {
		s.grant = grant
	}
	return nil
}

func (s *standaloneOAuth) saveGrant(grant oauthGrant) error {
	dir := filepath.Dir(s.opts.statePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".mcp-oauth-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	err = json.NewEncoder(temp).Encode(grant)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), s.opts.statePath); err != nil {
		return err
	}
	s.grant = grant
	return nil
}

func (s *standaloneOAuth) commands(input io.Reader) {
	fmt.Fprintln(s.terminal, "MCP OAuth terminal commands: allow CODE, deny CODE, revoke")
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		if err := s.command(fields); err != nil {
			fmt.Fprintln(s.terminal, err)
		} else {
			fmt.Fprintln(s.terminal, "OAuth command applied")
		}
	}
}

func (s *standaloneOAuth) command(fields []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(fields) == 1 && fields[0] == "revoke" {
		s.pending = nil
		// Disable the grant in memory even if persisting revocation fails.
		s.grant = oauthGrant{}
		if err := s.saveGrant(oauthGrant{}); err != nil {
			return fmt.Errorf("OAuth revoked for this process; could not persist revocation: %w", err)
		}
		return nil
	}
	if len(fields) != 2 || (fields[0] != "allow" && fields[0] != "deny") {
		return errors.New("use allow CODE, deny CODE, or revoke")
	}
	p := s.pending
	if p == nil || p.pairing != fields[1] || time.Now().After(p.expires) || p.decision != "" {
		return errors.New("no matching pending OAuth request")
	}
	p.decision = fields[0]
	return nil
}

func (s *standaloneOAuth) handler(mcpHandler http.Handler) http.Handler {
	route := s.opts.route
	if route == "" {
		route = "/mcp"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.resourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource"+route, s.resourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.serverMetadata)
	mux.HandleFunc("POST /oauth/register", s.register)
	mux.HandleFunc("POST /oauth/approve", s.approveInBrowser)
	mux.HandleFunc("GET /oauth/authorize", s.authorize)
	mux.HandleFunc("GET /oauth/pending", s.poll)
	mux.HandleFunc("POST /oauth/token", s.token)
	mux.Handle(route, http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		valid := ok && len(r.Header.Values("Authorization")) == 1 &&
			time.Now().Before(s.grant.Expires) && matchesToken(token, s.grant.Access)
		s.mu.Unlock()
		if s.headerDigest != "" {
			if s.headerName == "" || s.headerName == "Authorization" {
				valid = valid || (ok && len(r.Header.Values("Authorization")) == 1 && matchesToken(token, s.headerDigest))
			} else {
				valid = valid || (len(r.Header.Values(s.headerName)) == 1 && matchesToken(r.Header.Get(s.headerName), s.headerDigest))
			}
		}
		if !valid {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource%s"`, s.issuer, route))
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})))
	return mux
}

func oauthJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *standaloneOAuth) resourceMetadata(w http.ResponseWriter, _ *http.Request) {
	oauthJSON(w, http.StatusOK, map[string]any{
		"resource": s.opts.publicURL, "authorization_servers": []string{s.issuer}, "bearer_methods_supported": []string{"header"},
	})
}

func (s *standaloneOAuth) serverMetadata(w http.ResponseWriter, _ *http.Request) {
	oauthJSON(w, http.StatusOK, map[string]any{
		"issuer": s.issuer, "authorization_endpoint": s.issuer + "/oauth/authorize",
		"token_endpoint":        s.issuer + "/oauth/token",
		"registration_endpoint": s.issuer + "/oauth/register",
		"authorization_response_iss_parameter_supported": true,
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none", "client_secret_post", "client_secret_basic"},
	})
}

func (s *standaloneOAuth) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := q.Get("client_id")
	if (clientID != s.opts.clientID && !s.registeredClient(clientID)) || q.Get("redirect_uri") != s.opts.redirectURI {
		http.Error(w, "Unknown OAuth client or callback", http.StatusBadRequest)
		return
	}
	if q.Get("response_type") != "code" || q.Get("resource") != s.opts.publicURL ||
		q.Get("code_challenge_method") != "S256" || !pkceChallenge.MatchString(q.Get("code_challenge")) ||
		len(q.Get("state")) > 2048 || q.Get("state") == "" || q.Get("scope") != "" {
		s.callback(w, r, q.Get("state"), "error", "invalid_request")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && time.Now().Before(s.pending.expires) {
		http.Error(w, "An OAuth request is already pending. Deny it in the terminal or retry after it expires.", http.StatusTooManyRequests)
		return
	}
	ticket := rand.Text()
	p := &oauthRequest{
		clientID: clientID, ticket: ticket, pairing: rand.Text()[:8], state: q.Get("state"),
		challenge: q.Get("code_challenge"), expires: time.Now().Add(pendingLifetime),
	}
	s.pending = p
	fmt.Fprintf(s.terminal, "MCP OAuth request. Match code %s in your browser, then enter it in the browser or type allow %s / deny %s here.\n", p.pairing, p.pairing, p.pairing)
	s.approvalPage(w, p)
}

func (s *standaloneOAuth) approvalPage(w http.ResponseWriter, p *oauthRequest) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'")
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Wick MCP approval</title><h1>Allow MCP access?</h1><form method="post" action="/oauth/approve"><input type="hidden" name="ticket" value="%s"><label>Code from the Wick terminal <input name="pairing" required autocomplete="off"></label> <button>Allow</button></form><p>If you already approved in the terminal, <a href="/oauth/pending?ticket=%s">continue</a>.</p>`, p.ticket, p.ticket)
}

func (s *standaloneOAuth) approveInBrowser(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.Header.Get("Origin") != s.issuer || r.ParseForm() != nil {
		http.Error(w, "Invalid approval request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending
	if p == nil || time.Now().After(p.expires) || p.decision != "" ||
		!matchesToken(r.PostForm.Get("ticket"), tokenDigest(p.ticket)) ||
		!matchesToken(r.PostForm.Get("pairing"), tokenDigest(p.pairing)) {
		http.Error(w, "Invalid or expired approval code", http.StatusForbidden)
		return
	}
	p.decision = "allow"
	http.Redirect(w, r, "/oauth/pending?ticket="+p.ticket, http.StatusSeeOther)
}

func (s *standaloneOAuth) waitPage(w http.ResponseWriter, p *oauthRequest) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="2;url=/oauth/pending?ticket=%s"><title>Wick MCP approval</title><p>In your local terminal, type <strong>allow %s</strong> to approve this connection until you revoke it.</p>`, p.ticket, p.pairing)
}

func (s *standaloneOAuth) poll(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending
	if p == nil || p.ticket != r.URL.Query().Get("ticket") || p.codeDigest != "" {
		http.Error(w, "No pending request", http.StatusNotFound)
		return
	}
	switch {
	case time.Now().After(p.expires) || p.decision == "deny":
		s.pending = nil
		s.callback(w, r, p.state, "error", "access_denied")
	case p.decision == "allow":
		code := rand.Text()
		p.codeDigest = tokenDigest(code)
		s.callback(w, r, p.state, "code", code)
	default:
		s.waitPage(w, p)
	}
}

func (s *standaloneOAuth) callback(w http.ResponseWriter, r *http.Request, state, key, value string) {
	u, _ := url.Parse(s.opts.redirectURI)
	q := u.Query()
	q.Set("state", state)
	q.Set("iss", s.issuer)
	q.Set(key, value)
	u.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

func (s *standaloneOAuth) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if !((id == s.opts.clientID && matchesToken(secret, s.clientSecretDigest)) || (secret == "" && !ok && s.registeredClient(id))) {
		oauthJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	if resource := r.PostForm.Get("resource"); resource != "" && resource != s.opts.publicURL {
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_target"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	isCode := r.PostForm.Get("grant_type") == "authorization_code"
	valid := false
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		p := s.pending
		verifier := r.PostForm.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		valid = p != nil && p.clientID == id && time.Now().Before(p.expires) && p.decision == "allow" &&
			matchesToken(r.PostForm.Get("code"), p.codeDigest) && pkceVerifier.MatchString(verifier) &&
			base64.RawURLEncoding.EncodeToString(sum[:]) == p.challenge &&
			r.PostForm.Get("redirect_uri") == s.opts.redirectURI
	case "refresh_token":
		valid = (id == s.grant.ClientID || s.grant.ClientID == "" && id == s.opts.clientID) && matchesToken(r.PostForm.Get("refresh_token"), s.grant.Refresh)
	default:
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	if !valid {
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	access, refresh := rand.Text(), rand.Text()
	if err := s.saveGrant(oauthGrant{ClientID: id, Binding: s.binding, Access: tokenDigest(access), Refresh: tokenDigest(refresh), Expires: time.Now().Add(accessLifetime)}); err != nil {
		fmt.Fprintln(s.terminal, "Could not persist OAuth grant:", err)
		oauthJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	if isCode {
		s.pending = nil
	}
	oauthJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": int(accessLifetime.Seconds()),
	})
}
