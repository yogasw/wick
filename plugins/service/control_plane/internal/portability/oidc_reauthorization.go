package portability

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
)

// oidcClockSkew is how far a provider's iat may run ahead of our clock.
const oidcClockSkew = 30 * time.Second

var ErrOIDCReauthorizationProof = errors.New("OIDC account proof not verified")

// OIDCReauthorizationExpected comes from the existing account and server-side callback state.
type OIDCReauthorizationExpected struct{ Issuer, Subject, ClientID, Nonce string }

// OIDCTrustedRSAResolver uses the configured issuer's trusted key set. It must not
// follow token headers or do discovery from an untrusted issuer.
type OIDCTrustedRSAResolver func(context.Context, string, string) (*rsa.PublicKey, error)

type VerifiedOIDCIdentity struct {
	Issuer, Subject, ClientID string
	AccessTokenBound          bool
}

type oidcRecoveryClaims struct {
	jwt.RegisteredClaims
	Nonce           string `json:"nonce"`
	AuthorizedParty string `json:"azp"`
	AccessTokenHash string `json:"at_hash"`
}

// VerifyOIDCReauthorization accepts a narrow single-audience RS256 profile.
// Provide the exact access token whenever it is to be used; then at_hash is
// required. The result is provider evidence, not owner ACL or a receipt.
func VerifyOIDCReauthorization(ctx context.Context, now time.Time, expected OIDCReauthorizationExpected, idToken, accessToken string, resolve OIDCTrustedRSAResolver) (VerifiedOIDCIdentity, error) {
	denied := VerifiedOIDCIdentity{}
	if resolve == nil || ctx.Err() != nil || now.IsZero() || !validOIDCExpected(expected) || len(idToken) > 16384 || len(accessToken) > 16384 {
		return denied, ErrOIDCReauthorizationProof
	}
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 || !uniqueOIDCObject(parts[0]) || !uniqueOIDCObject(parts[1]) {
		return denied, ErrOIDCReauthorizationProof
	}
	claims := &oidcRecoveryClaims{}
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(expected.Issuer),
		jwt.WithAudience(expected.ClientID), jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(func() time.Time { return now }), jwt.WithStrictDecoding())
	parsed, err := parser.ParseWithClaims(idToken, claims, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodRS256 || claims.Issuer != expected.Issuer {
			return nil, ErrOIDCReauthorizationProof
		}
		for _, field := range []string{"jwk", "jku", "x5u", "x5c", "crit"} {
			if _, ok := token.Header[field]; ok {
				return nil, ErrOIDCReauthorizationProof
			}
		}
		kid, ok := token.Header["kid"].(string)
		if !ok || !validOIDCProofValue(kid, 128) {
			return nil, ErrOIDCReauthorizationProof
		}
		key, err := resolve(ctx, expected.Issuer, kid)
		if err != nil || key == nil || key.N == nil || key.N.Sign() <= 0 || key.N.BitLen() < 2048 || key.N.BitLen() > 4096 || key.E != 65537 {
			return nil, ErrOIDCReauthorizationProof
		}
		return key, nil
	})
	if err != nil || parsed == nil || !parsed.Valid || ctx.Err() != nil || claims.Subject != expected.Subject ||
		len(claims.Audience) != 1 || claims.Audience[0] != expected.ClientID ||
		(claims.AuthorizedParty != "" && claims.AuthorizedParty != expected.ClientID) ||
		subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expected.Nonce)) != 1 ||
		claims.IssuedAt == nil || claims.IssuedAt.Time.Before(now.Add(-5*time.Minute)) ||
		// iat is checked here rather than by the parser so a provider clock a
		// little ahead of ours is tolerated while exp stays strict.
		claims.IssuedAt.Time.After(now.Add(oidcClockSkew)) {
		return denied, ErrOIDCReauthorizationProof
	}
	if accessToken != "" {
		sum := sha256.Sum256([]byte(accessToken))
		want := base64.RawURLEncoding.EncodeToString(sum[:16])
		if subtle.ConstantTimeCompare([]byte(want), []byte(claims.AccessTokenHash)) != 1 {
			return denied, ErrOIDCReauthorizationProof
		}
	} else if claims.AccessTokenHash != "" {
		return denied, ErrOIDCReauthorizationProof
	}
	return VerifiedOIDCIdentity{Issuer: expected.Issuer, Subject: expected.Subject, ClientID: expected.ClientID, AccessTokenBound: accessToken != ""}, nil
}

func validOIDCExpected(v OIDCReauthorizationExpected) bool {
	issuer, err := url.Parse(v.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil || issuer.RawQuery != "" || issuer.ForceQuery || issuer.Fragment != "" {
		return false
	}
	return validOIDCProofValue(v.Issuer, 512) && validOIDCProofValue(v.Subject, 255) &&
		validOIDCProofValue(v.ClientID, 255) && len(v.Nonce) >= 16 && validOIDCProofValue(v.Nonce, 255)
}

func validOIDCProofValue(s string, max int) bool {
	if len(s) == 0 || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func uniqueOIDCObject(segment string) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(segment)
	if err != nil || !utf8.Valid(b) {
		return false
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok || seen[strings.ToLower(name)] {
			return false
		}
		lower := strings.ToLower(name)
		switch lower {
		case "alg", "kid", "typ", "iss", "sub", "aud", "exp", "iat", "nbf", "jti", "nonce", "azp", "at_hash", "jwk", "jku", "x5u", "x5c", "crit":
			if name != lower {
				return false
			}
		}
		seen[lower] = true
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return false
		}
	}
	tok, err = d.Token()
	if err != nil || tok != json.Delim('}') {
		return false
	}
	_, err = d.Token()
	return err == io.EOF
}
