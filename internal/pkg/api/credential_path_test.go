package api

import "testing"

// The OAuth token exchange posts code, code_verifier and refresh_token as
// a form body, which the JSON sanitizer cannot redact: the path itself
// must be flagged.
func TestIsCredentialPathCoversOAuthToken(t *testing.T) {
	for _, p := range []string{"/oauth/token", "/auth/login-password", "/admin/variables/x"} {
		if !isCredentialPath(p) {
			t.Errorf("%s must be a credential path", p)
		}
	}
	for _, p := range []string{"/oauth/register", "/mcp", "/"} {
		if isCredentialPath(p) {
			t.Errorf("%s must not be a credential path", p)
		}
	}
}
