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
	if len(request.RedirectURIs) != 1 || request.RedirectURIs[0] != s.opts.redirectURI {
		oauthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
		return
	}
	nonce := rand.Text()
	oauthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  nonce + "." + s.registrationSignature(nonce),
		"redirect_uris":              request.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// A signed identifier avoids an unbounded public registration store. Its key
// is tied to the local profile and the exact configured redirect URI.
func (s *standaloneOAuth) registrationSignature(nonce string) string {
	mac := hmac.New(sha256.New, []byte(s.registrationKey))
	mac.Write([]byte("wick-mcp-registration:" + nonce))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *standaloneOAuth) registeredClient(id string) bool {
	nonce, mac, ok := strings.Cut(id, ".")
	return ok && len(nonce) == 26 && hmac.Equal([]byte(mac), []byte(s.registrationSignature(nonce)))
}
