package plugin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

func (s *standaloneOAuth) register(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&request); err != nil ||
		(request.AuthMethod != "" && request.AuthMethod != "none") {
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	if len(request.RedirectURIs) != 1 || !s.allowedRedirect(request.RedirectURIs[0]) {
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
		return
	}
	nonce := rand.Text()
	oauthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  nonce + "." + base64.RawURLEncoding.EncodeToString([]byte(request.RedirectURIs[0])) + "." + s.registrationSignature(nonce, request.RedirectURIs[0]),
		"redirect_uris":              request.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// A signed identifier avoids an unbounded public registration store. Its key
// is tied to the local profile and the exact configured redirect URI.
func (s *standaloneOAuth) registrationSignature(nonce, redirect string) string {
	mac := hmac.New(sha256.New, []byte(s.registrationKey))
	mac.Write([]byte("wick-mcp-registration:" + nonce))
	// Keep existing registrations for the primary callback valid.
	if redirect != s.opts.redirectURI {
		mac.Write([]byte("\x00" + redirect))
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

const maxOAuthRedirectLength = 512

func validOAuthClientRedirect(raw string) bool {
	if len(raw) == 0 || len(raw) > maxOAuthRedirectLength {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(raw, "#") || u.ForceQuery {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		port, err := strconv.Atoi(u.Port())
		return err == nil && port > 0 && port <= 65535
	default:
		return false
	}
}

func callbackLabel(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "unknown callback"
	}
	return strconv.Quote(u.Scheme + "://" + u.Host + u.EscapedPath())
}

func (s *standaloneOAuth) allowedRedirect(redirect string) bool {
	return validOAuthClientRedirect(redirect) && (len(s.opts.redirectWhitelist) == 0 || slices.Contains(s.opts.redirectWhitelist, redirect))
}

func (s *standaloneOAuth) registeredRedirect(id string) string {
	if len(id) > 26+2+base64.RawURLEncoding.EncodedLen(maxOAuthRedirectLength)+43 {
		return ""
	}
	parts := strings.Split(id, ".")
	if len(parts) == 3 && len(parts[0]) == 26 && len(parts[2]) == 43 {
		raw, err := base64.RawURLEncoding.DecodeString(parts[1])
		redirect := string(raw)
		if err == nil && s.allowedRedirect(redirect) && hmac.Equal([]byte(parts[2]), []byte(s.registrationSignature(parts[0], redirect))) {
			return redirect
		}
		return ""
	}
	// Continue to recognize clients created before the redirect was embedded.
	if len(parts) == 2 && len(parts[0]) == 26 && len(parts[1]) == 43 {
		for _, redirect := range []string{s.opts.redirectURI, s.opts.extraRedirect} {
			if s.allowedRedirect(redirect) && hmac.Equal([]byte(parts[1]), []byte(s.registrationSignature(parts[0], redirect))) {
				return redirect
			}
		}
	}
	return ""
}
