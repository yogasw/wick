package sso

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/yogasw/wick/internal/entity"
)

var cloudflareTeamPattern = regexp.MustCompile(`^https://[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.cloudflareaccess\.com$`)
var cloudflareAudiencePattern = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

func validCloudflareTeam(team string) bool { return cloudflareTeamPattern.MatchString(team) }
func validCloudflareAudience(audience string) bool {
	return cloudflareAudiencePattern.MatchString(audience)
}

func providerEnabled(p entity.SSOProvider) bool {
	if !p.Enabled {
		return false
	}
	switch p.Provider {
	case entity.SSOProviderGoogle:
		return p.ClientID != "" && p.ClientSecret != ""
	case entity.SSOProviderCloudflare:
		return validCloudflareTeam(p.CloudflareTeamDomain) && validCloudflareAudience(p.CloudflareAudience)
	default:
		return false
	}
}

// Enabled reports whether a specific provider is configured and enabled.
func (s *Service) Enabled(provider string) bool {
	p, ok := s.Get(provider)
	return ok && providerEnabled(p)
}

type accessClaims struct {
	jwt.RegisteredClaims
	Email string `json:"email"`
	Type  string `json:"type"`
}

type accessKey struct {
	ID        string `json:"kid"`
	Type      string `json:"kty"`
	Algorithm string `json:"alg"`
	N         string `json:"n"`
	E         string `json:"e"`
}

func (k accessKey) publicKey() (*rsa.PublicKey, error) {
	n, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, err
	}
	e, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil || len(e) > 4 || len(e) == 0 {
		return nil, errors.New("invalid RSA exponent")
	}
	exponent := new(big.Int).SetBytes(e).Int64()
	modulus := new(big.Int).SetBytes(n)
	if modulus.BitLen() < 2048 || exponent < 3 || exponent > 2147483647 || exponent%2 == 0 {
		return nil, errors.New("invalid RSA key")
	}
	return &rsa.PublicKey{N: modulus, E: int(exponent)}, nil
}

// AccessIdentity is derived only from a verified application assertion.
type AccessIdentity struct {
	Email     string
	ExpiresAt time.Time
	Issuer    string
	Audience  string
}

func verifyAccessJWT(raw, issuer, audience string, keys []accessKey) (AccessIdentity, error) {
	if raw == "" || len(raw) > 16384 {
		return AccessIdentity{}, errors.New("missing or invalid Access assertion")
	}
	claims := &accessClaims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		kid, ok := token.Header["kid"].(string)
		if !ok || kid == "" {
			return nil, errors.New("missing key ID")
		}
		for _, key := range keys {
			if key.ID == kid && key.Type == "RSA" && (key.Algorithm == "" || key.Algorithm == "RS256") {
				return key.publicKey()
			}
		}
		return nil, errors.New("unknown signing key")
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(issuer), jwt.WithAudience(audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !token.Valid {
		return AccessIdentity{}, errors.New("invalid Access assertion")
	}
	// Access service tokens and non-application tokens cannot identify a human.
	address, err := mail.ParseAddress(claims.Email)
	if err != nil || address.Address != claims.Email || claims.Subject == "" || claims.Type != "app" {
		return AccessIdentity{}, errors.New("Access assertion has no human identity")
	}
	return AccessIdentity{Email: strings.ToLower(claims.Email), ExpiresAt: claims.ExpiresAt.Time, Issuer: issuer, Audience: audience}, nil
}

// Cloudflare rotates Access signing keys every few weeks and publishes the
// next key ahead of time, so a short cache is safe. Without it every
// unauthenticated hit carrying a (possibly forged) assertion header made an
// outbound certs fetch; a forged header on a direct-origin request could
// turn Wick into a request amplifier toward the team domain.
const (
	accessKeysTTL        = 10 * time.Minute
	accessKeysMinRefresh = 30 * time.Second
)

type accessKeySet struct {
	keys    []accessKey
	fetched time.Time
}

var (
	accessKeysMu    sync.Mutex
	accessKeysCache = map[string]accessKeySet{}
	// fetchAccessKeys is a variable so tests can count fetches.
	fetchAccessKeys = fetchAccessKeysHTTP
)

func fetchAccessKeysHTTP(ctx context.Context, team string) ([]accessKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, team+"/cdn-cgi/access/certs", nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Access signing keys unavailable")
	}
	var jwks struct {
		Keys []accessKey `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&jwks); err != nil {
		return nil, err
	}
	return jwks.Keys, nil
}

// accessKeys returns the cached key set for team. It refetches when the
// cache is older than accessKeysTTL, or when the token names a key ID the
// cache does not know (a rotation) — the latter at most once per
// accessKeysMinRefresh so unknown kids cannot force a fetch per request.
func accessKeys(ctx context.Context, team, kid string) ([]accessKey, error) {
	accessKeysMu.Lock()
	defer accessKeysMu.Unlock()
	set, ok := accessKeysCache[team]
	age := time.Since(set.fetched)
	known := false
	for _, k := range set.keys {
		if k.ID == kid {
			known = true
			break
		}
	}
	if ok && age < accessKeysTTL && (known || age < accessKeysMinRefresh) {
		return set.keys, nil
	}
	keys, err := fetchAccessKeys(ctx, team)
	if err != nil {
		if ok && age < accessKeysTTL {
			return set.keys, nil
		}
		return nil, err
	}
	accessKeysCache[team] = accessKeySet{keys: keys, fetched: time.Now()}
	return keys, nil
}

// unverifiedKeyID reads the kid header without trusting anything else in
// the token; it only chooses which cached key set to look in.
func unverifiedKeyID(raw string) string {
	header, _, ok := strings.Cut(raw, ".")
	if !ok {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return ""
	}
	var h struct {
		Kid string `json:"kid"`
	}
	if json.Unmarshal(b, &h) != nil {
		return ""
	}
	return h.Kid
}

// CloudflareEmail verifies the signed application assertion against the
// configured team and AUD. Never trust the unsigned authenticated-email header.
func (s *Service) CloudflareEmail(ctx context.Context, assertion string) (AccessIdentity, error) {
	p, ok := s.Get(entity.SSOProviderCloudflare)
	if !ok || !providerEnabled(p) || assertion == "" || len(assertion) > 16384 {
		return AccessIdentity{}, errors.New("Cloudflare login unavailable")
	}
	kid := unverifiedKeyID(assertion)
	if kid == "" {
		return AccessIdentity{}, errors.New("invalid Access assertion")
	}
	keys, err := accessKeys(ctx, p.CloudflareTeamDomain, kid)
	if err != nil {
		return AccessIdentity{}, err
	}
	return verifyAccessJWT(assertion, p.CloudflareTeamDomain, p.CloudflareAudience, keys)
}
