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
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	route             string
	publicURL         string
	clientID          string
	redirectURI       string
	extraRedirect     string
	redirectWhitelist []string
	statePath         string
}

// oauthGrant stores only token digests. The refresh grant survives restarts
// until the local operator revokes its client grant.
type oauthGrant struct {
	RedirectURI string `json:",omitempty"`
	ApprovedAt  time.Time
	ClientID    string
	Binding     string
	Access      string
	Refresh     string
	Expires     time.Time
}

type oauthRequest struct {
	redirectURI string
	clientID    string
	ticket      string
	pairing     string
	state       string
	challenge   string
	codeDigest  string
	expires     time.Time
	decision    string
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

	*standaloneOAuthState
}

type standaloneOAuthState struct {
	mu      sync.Mutex
	pending map[string]*oauthRequest
	grants  map[string]oauthGrant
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
	if !validOAuthClientRedirect(opts.redirectURI) {
		return nil, errors.New("--oauth-redirect-uri must be an HTTPS or loopback callback URL")
	}
	if opts.extraRedirect != "" {
		if !validOAuthClientRedirect(opts.extraRedirect) {
			return nil, errors.New("--oauth-allow-redirect must be an HTTPS or loopback callback URL")
		}
	}
	for _, redirect := range opts.redirectWhitelist {
		if !validOAuthClientRedirect(redirect) {
			return nil, errors.New("oauth_redirect_whitelist contains an invalid callback")
		}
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
	s := &standaloneOAuth{opts: opts, issuer: issuer, clientSecretDigest: tokenDigest(secret), binding: binding, registrationKey: tokenDigest("registration\x00" + binding + "\x00" + secret), terminal: terminal, standaloneOAuthState: &standaloneOAuthState{grants: make(map[string]oauthGrant)}}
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
	const maxGrantFile = 256 << 10
	if !info.Mode().IsRegular() || info.Size() > maxGrantFile {
		return errors.New("invalid OAuth grant file")
	}
	var state struct {
		oauthGrant
		ApprovedClients []oauthGrant `json:"approved_clients"`
	}
	if err := json.NewDecoder(io.LimitReader(f, maxGrantFile)).Decode(&state); err != nil {
		return fmt.Errorf("decode OAuth grants: %w", err)
	}
	if state.Binding == s.binding && state.Refresh != "" {
		if state.ClientID == "" {
			state.ClientID = s.opts.clientID
		}
		state.ApprovedClients = append(state.ApprovedClients, state.oauthGrant)
	}
	for _, grant := range state.ApprovedClients {
		if grant.Binding == s.binding && grant.ClientID != "" {
			s.grants[grant.ClientID] = grant
		}
	}
	return nil
}

type approvedOAuthClient struct {
	ClientID   string    `json:"client_id"`
	Callback   string    `json:"callback"`
	ApprovedAt time.Time `json:"approved_at"`
}

func (s *standaloneOAuth) grantRedirect(grant oauthGrant) string {
	if grant.RedirectURI != "" {
		return grant.RedirectURI
	}
	return s.opts.redirectURI
}

func (s *standaloneOAuth) approvedClients() []approvedOAuthClient {
	clients := make([]approvedOAuthClient, 0)
	if s == nil {
		return clients
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(s.grants)) {
		grant := s.grants[id]
		if s.allowedRedirect(s.grantRedirect(grant)) {
			clients = append(clients, approvedOAuthClient{id, s.grantRedirect(grant), grant.ApprovedAt})
		}
	}
	return clients
}

func (s *standaloneOAuth) saveGrants(grants map[string]oauthGrant) error {
	dir := filepath.Dir(s.opts.statePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".mcp-oauth-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	state := struct {
		ApprovedClients []oauthGrant `json:"approved_clients"`
		Origin          string       `json:"callback_origin"`
	}{ApprovedClients: make([]oauthGrant, 0, len(grants))}
	callback, _ := url.Parse(s.opts.redirectURI)
	state.Origin = callback.Scheme + "://" + callback.Host
	for _, id := range slices.Sorted(maps.Keys(grants)) {
		state.ApprovedClients = append(state.ApprovedClients, grants[id])
	}
	encoder := json.NewEncoder(temp)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(state)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), s.opts.statePath); err != nil {
		return err
	}
	s.grants = grants
	return nil
}

func (s *standaloneOAuth) commands(input io.Reader) {
	fmt.Fprintln(s.terminal, "MCP OAuth terminal commands: y/n, allow CODE, deny CODE, clients, revoke [CLIENT_ID]")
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
	if len(fields) == 1 && fields[0] == "clients" {
		if len(s.grants) == 0 {
			fmt.Fprintln(s.terminal, "No approved OAuth clients.")
		}
		for _, id := range slices.Sorted(maps.Keys(s.grants)) {
			fmt.Fprintf(s.terminal, "%s  %s  approved %s\n", id, s.grantRedirect(s.grants[id]), s.grants[id].ApprovedAt.Format(time.RFC3339))
		}
		return nil
	}
	if (len(fields) == 1 || len(fields) == 2) && fields[0] == "revoke" {
		remaining := maps.Clone(s.grants)
		if len(fields) == 1 {
			clear(s.pending)
			clear(remaining)
		} else {
			if _, ok := remaining[fields[1]]; !ok {
				return errors.New("no matching approved client")
			}
			delete(remaining, fields[1])
			maps.DeleteFunc(s.pending, func(_ string, p *oauthRequest) bool { return p.clientID == fields[1] })
		}
		s.grants = remaining
		if err := s.saveGrants(remaining); err != nil {
			return fmt.Errorf("OAuth revoked for this process; could not persist revocation: %w", err)
		}
		return nil
	}
	var decision string
	if len(fields) == 1 {
		switch strings.ToLower(fields[0]) {
		case "l", "pending", "later":
			s.showPending()
			return nil
		case "y":
			decision = "allow"
		case "n":
			decision = "deny"
		}
	}
	if len(fields) == 2 && (fields[0] == "allow" || fields[0] == "deny") {
		decision = fields[0]
	}
	if decision == "" {
		return errors.New("use y/n, allow CODE, deny CODE, clients, or revoke [CLIENT_ID]")
	}
	var p *oauthRequest
	for _, request := range s.pending {
		if time.Now().After(request.expires) || request.decision != "" {
			continue
		}
		if len(fields) == 2 && !strings.EqualFold(request.pairing, fields[1]) {
			continue
		}
		if p != nil {
			return errors.New("multiple OAuth requests pending; use l, then allow CODE or deny CODE")
		}
		p = request
	}
	if p == nil {
		return errors.New("no matching pending OAuth request")
	}
	p.decision = decision
	return nil
}

// showPending runs under the OAuth state lock.
func (s *standaloneOAuth) showPending() {
	var waiting []*oauthRequest
	for _, request := range s.pending {
		if time.Now().Before(request.expires) && request.decision == "" {
			waiting = append(waiting, request)
		}
	}
	slices.SortFunc(waiting, func(a, b *oauthRequest) int { return a.expires.Compare(b.expires) })
	if len(waiting) == 0 {
		fmt.Fprintln(s.terminal, "No pending OAuth requests.")
		return
	}
	for _, p := range waiting {
		fmt.Fprintf(s.terminal, "  %s  %s  expires in %s\n", p.pairing, callbackLabel(p.redirectURI), time.Until(p.expires).Round(time.Second))
	}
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
	mux.HandleFunc("GET /oauth/authorize", s.authorize)
	mux.HandleFunc("GET /oauth/pending", s.poll)
	mux.HandleFunc("POST /oauth/token", s.token)
	mux.Handle(route, http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		valid := false
		if ok && len(r.Header.Values("Authorization")) == 1 {
			for _, grant := range s.grants {
				if s.allowedRedirect(s.grantRedirect(grant)) && time.Now().Before(grant.Expires) && matchesToken(token, grant.Access) {
					valid = true
					break
				}
			}
		}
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
	redirect := s.registeredRedirect(clientID)
	if clientID == s.opts.clientID {
		redirect = s.opts.redirectURI
	}
	if !s.allowedRedirect(redirect) || q.Get("redirect_uri") != redirect {
		http.Error(w, "Unknown OAuth client or callback", http.StatusBadRequest)
		return
	}
	if q.Get("response_type") != "code" || q.Get("resource") != s.opts.publicURL ||
		q.Get("code_challenge_method") != "S256" || !pkceChallenge.MatchString(q.Get("code_challenge")) ||
		len(q.Get("state")) > 2048 || q.Get("state") == "" || q.Get("scope") != "" {
		s.callback(w, r, redirect, q.Get("state"), "error", "invalid_request")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.pending, func(_ string, p *oauthRequest) bool { return time.Now().After(p.expires) })
	if len(s.pending) >= 16 {
		http.Error(w, "Too many pending OAuth requests. Try again shortly.", http.StatusTooManyRequests)
		return
	}
	ticket := rand.Text()
	p := &oauthRequest{
		clientID: clientID, redirectURI: redirect, ticket: ticket, pairing: rand.Text()[:8], state: q.Get("state"),
		challenge: q.Get("code_challenge"), expires: time.Now().Add(pendingLifetime),
	}
	if s.pending == nil {
		s.pending = make(map[string]*oauthRequest)
	}
	s.pending[ticket] = p
	fmt.Fprintf(s.terminal, "MCP OAuth request to %s (code %s). Reply y/n for one request, or l to list and choose.\n", callbackLabel(redirect), p.pairing)
	s.waitPage(w, p)
}

func (s *standaloneOAuth) waitPage(w http.ResponseWriter, p *oauthRequest) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="2;url=/oauth/pending?ticket=%s"><title>Wick MCP approval</title><h1>Waiting for approval</h1><p>Check the Wick terminal to approve this connection.</p>`, p.ticket)
}

func (s *standaloneOAuth) poll(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending[r.URL.Query().Get("ticket")]
	if p == nil || p.codeDigest != "" || !s.allowedRedirect(p.redirectURI) {
		http.Error(w, "No pending request", http.StatusNotFound)
		return
	}
	switch {
	case time.Now().After(p.expires) || p.decision == "deny":
		delete(s.pending, p.ticket)
		s.callback(w, r, p.redirectURI, p.state, "error", "access_denied")
	case p.decision == "allow":
		code := rand.Text()
		p.codeDigest = tokenDigest(code)
		s.callback(w, r, p.redirectURI, p.state, "code", code)
	default:
		s.waitPage(w, p)
	}
}

func (s *standaloneOAuth) callback(w http.ResponseWriter, r *http.Request, redirect, state, key, value string) {
	u, _ := url.Parse(redirect)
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
	var redirect string
	if id == s.opts.clientID && matchesToken(secret, s.clientSecretDigest) {
		redirect = s.opts.redirectURI
	} else if secret == "" && !ok {
		redirect = s.registeredRedirect(id)
	}
	if !s.allowedRedirect(redirect) {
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
	var codeTicket string
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		var p *oauthRequest
		for ticket, request := range s.pending {
			if request.clientID == id && request.codeDigest != "" && matchesToken(r.PostForm.Get("code"), request.codeDigest) {
				p, codeTicket = request, ticket
				break
			}
		}
		verifier := r.PostForm.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		valid = p != nil && p.clientID == id && time.Now().Before(p.expires) && p.decision == "allow" &&
			pkceVerifier.MatchString(verifier) &&
			base64.RawURLEncoding.EncodeToString(sum[:]) == p.challenge &&
			p.redirectURI == redirect && r.PostForm.Get("redirect_uri") == redirect
	case "refresh_token":
		valid = s.grantRedirect(s.grants[id]) == redirect && matchesToken(r.PostForm.Get("refresh_token"), s.grants[id].Refresh)
	default:
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	if !valid {
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	access, refresh := rand.Text(), rand.Text()
	if _, exists := s.grants[id]; !exists && len(s.grants) >= 100 {
		oauthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	grants := maps.Clone(s.grants)
	approvedAt := grants[id].ApprovedAt
	if isCode || approvedAt.IsZero() {
		approvedAt = time.Now()
	}
	grants[id] = oauthGrant{ClientID: id, RedirectURI: redirect, Binding: s.binding, Access: tokenDigest(access), Refresh: tokenDigest(refresh), Expires: time.Now().Add(accessLifetime), ApprovedAt: approvedAt}
	if err := s.saveGrants(grants); err != nil {
		fmt.Fprintln(s.terminal, "Could not persist OAuth grant:", err)
		oauthJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	if isCode {
		delete(s.pending, codeTicket)
	}
	oauthJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": int(accessLifetime.Seconds()),
	})
}
