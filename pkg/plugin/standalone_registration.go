package plugin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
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
		"client_id":                  nonce + "." + s.registrationSignature(nonce, request.RedirectURIs[0]),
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

func (s *standaloneOAuth) allowedRedirect(redirect string) bool {
	return redirect != "" && (redirect == s.opts.redirectURI || redirect == s.opts.extraRedirect)
}

func (s *standaloneOAuth) registeredRedirect(id string) string {
	nonce, mac, ok := strings.Cut(id, ".")
	if !ok || len(nonce) != 26 || len(mac) != 43 {
		return ""
	}
	for _, redirect := range []string{s.opts.redirectURI, s.opts.extraRedirect} {
		if redirect != "" && hmac.Equal([]byte(mac), []byte(s.registrationSignature(nonce, redirect))) {
			return redirect
		}
	}
	return ""
}
