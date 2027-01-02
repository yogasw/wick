// Package oauth implements the minimal OAuth 2.1 authorization server
// every spec-compliant MCP client (notably Claude.ai web) requires.
//
// Surface — all served from the same wick HTTP origin:
//
//	GET  /.well-known/oauth-protected-resource (RFC 9728)
//	GET  /.well-known/oauth-authorization-server (RFC 8414)
//	POST /oauth/register                       Dynamic Client Registration (RFC 7591)
//	GET  /oauth/authorize                      PKCE authorization (RFC 7636)
//	POST /oauth/token                          code + refresh exchange (RFC 6749 §4.1, §6)
//
// Design choices, deliberately narrow:
//
//   - Tokens are opaque random hex strings, hashed at rest. We do NOT
//     issue JWTs — same authentication strength, no key-management
//     burden, and the validator is a single DB lookup. JWTs can layer
//     in later if/when we need stateless validation across replicas.
//   - Public clients only (PKCE mandatory). MCP authorization spec
//     explicitly requires PKCE for all clients, so the simplification
//     costs us nothing.
//   - The user-agent dance reuses wick's existing cookie session: at
//     /auth/oauth/authorize we check for a logged-in user, redirect to
//     /auth/login if missing, then render the explicit consent page.
//     The advertised /oauth/authorize redirects to this browser route.
//   - Refresh tokens rotate on every redemption per OAuth BCP. Reuse
//     of a rotated refresh triggers chain-wide revocation.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/credentialpause"
	"github.com/yogasw/wick/internal/entity"
)

// Token TTLs. Conservative defaults — short access lifetime keeps
// blast radius small if a token leaks; long refresh keeps re-auth
// rare for active clients.
const (
	AccessTokenTTL  = 1 * time.Hour
	RefreshTokenTTL = 30 * 24 * time.Hour
	AuthCodeTTL     = 5 * time.Minute

	// Token wire prefixes. The bearer middleware inspects these to
	// route to the right validator (PAT vs OAuth).
	AccessTokenPrefix  = "wick_oat_"
	RefreshTokenPrefix = "wick_ort_"
)

// ErrInvalid is the uniform "something is wrong with this request"
// signal for /token. Mapped to "invalid_grant" or "invalid_token"
// at the HTTP layer.
var ErrInvalid = errors.New("invalid")

// Service holds the OAuth runtime — repo handle plus the issuer URL
// (used in metadata documents and verified against token aud claim
// when we eventually add JWTs).
type Service struct {
	repo   *Repo
	issuer string // e.g. "https://wick.example.com" (no trailing slash)
}

func NewService(r *Repo, issuer string) *Service {
	return &Service{repo: r, issuer: strings.TrimRight(issuer, "/")}
}

func NewServiceFromDB(db *gorm.DB, issuer string) *Service {
	return NewService(NewRepo(db), issuer)
}

// Issuer returns the canonical issuer URL. Exposed so the .well-known
// handlers can render the metadata documents.
func (s *Service) Issuer() string { return s.issuer }

// SetIssuer overrides the issuer URL — useful when the app_url config
// changes after the service is constructed (admin saves a new URL via
// /admin/configs, no restart).
func (s *Service) SetIssuer(issuer string) {
	s.issuer = strings.TrimRight(issuer, "/")
}

// ── Dynamic Client Registration (RFC 7591) ───────────────────────────

// RegisterClientParams are the inbound DCR fields wick honors. We
// ignore the optional metadata (logo_uri, tos_uri, ...) — keeping the
// happy path tiny.
type RegisterClientParams struct {
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// RegisterClient stores a new client and returns the freshly minted
// client_id. ClientName defaults to "MCP client" when empty so the
// admin UI never shows a blank row.
func (s *Service) RegisterClient(ctx context.Context, p RegisterClientParams) (*entity.OAuthClient, error) {
	if len(p.RedirectURIs) == 0 {
		return nil, errors.New("redirect_uris is required")
	}
	for _, u := range p.RedirectURIs {
		if u == "" {
			return nil, errors.New("redirect_uris must not contain empty strings")
		}
	}
	if p.ClientName == "" {
		p.ClientName = "MCP client"
	}
	clientID, err := randomID("wick_app_", 16)
	if err != nil {
		return nil, fmt.Errorf("generate client_id: %w", err)
	}
	c := &entity.OAuthClient{
		ClientID:     clientID,
		Name:         p.ClientName,
		RedirectURIs: encodeRedirectURIs(p.RedirectURIs),
	}
	if err := s.repo.CreateClient(ctx, c); err != nil {
		return nil, fmt.Errorf("save client: %w", err)
	}
	return c, nil
}

// LookupClient returns the client by ID, or an error when missing.
func (s *Service) LookupClient(ctx context.Context, clientID string) (*entity.OAuthClient, error) {
	return s.repo.GetClient(ctx, clientID)
}

// ValidateRedirectURI reports whether redirectURI is one of the
// strings the client registered. Strict equality — the OAuth spec
// allows no fuzzy matching.
func ValidateRedirectURI(client *entity.OAuthClient, redirectURI string) bool {
	for _, u := range decodeRedirectURIs(client.RedirectURIs) {
		if u == redirectURI {
			return true
		}
	}
	return false
}

// ── Authorization code (RFC 6749 §4.1 + RFC 7636 PKCE) ───────────────

// IssueAuthCodeParams bundles the values /authorize stamps onto a
// new code row.
type IssueAuthCodeParams struct {
	ClientID            string
	UserID              string
	RedirectURI         string
	Scope               string
	CodeChallenge       string
	CodeChallengeMethod string // "S256" — wick rejects "plain" per OAuth 2.1
}

// IssueAuthCode mints a new authorization code, stores the PKCE
// challenge, and returns the opaque code string.
func (s *Service) IssueAuthCode(ctx context.Context, p IssueAuthCodeParams) (string, error) {
	if p.CodeChallenge == "" {
		return "", errors.New("code_challenge required")
	}
	if p.CodeChallengeMethod != "S256" {
		return "", errors.New("code_challenge_method must be S256")
	}
	if err := s.repo.requireGrantActive(ctx, p.UserID, p.ClientID); err != nil {
		return "", err
	}
	code, err := randomHex(32)
	if err != nil {
		return "", fmt.Errorf("generate code: %w", err)
	}
	row := &entity.OAuthAuthorizationCode{
		Code:                code,
		ClientID:            p.ClientID,
		UserID:              p.UserID,
		RedirectURI:         p.RedirectURI,
		Scope:               p.Scope,
		CodeChallenge:       p.CodeChallenge,
		CodeChallengeMethod: p.CodeChallengeMethod,
		ExpiresAt:           time.Now().Add(AuthCodeTTL),
	}
	if err := s.repo.CreateAuthCode(ctx, row); err != nil {
		return "", fmt.Errorf("save auth code: %w", err)
	}
	return code, nil
}

// ── /token grant handlers ────────────────────────────────────────────

// TokenPair is the response shape /token returns and the bearer
// middleware works against. AccessToken / RefreshToken are plaintext
// — only crossing the wire on this single response. After that, only
// hashes survive in the DB.
type TokenPair struct {
	AccessToken    string
	RefreshToken   string
	AccessExpires  time.Duration
	RefreshExpires time.Duration
}

// ExchangeAuthCode redeems an authorization code per RFC 6749 §4.1.3
// + RFC 7636 §4.6 (PKCE verification). Marks the code used so a
// replay fails atomically.
func (s *Service) ExchangeAuthCode(ctx context.Context, code, clientID, redirectURI, codeVerifier string) (*TokenPair, error) {
	if code == "" || clientID == "" || codeVerifier == "" {
		return nil, ErrInvalid
	}
	row, err := s.repo.ConsumeAuthCode(ctx, code, func(repo *Repo, row *entity.OAuthAuthorizationCode) error {
		if row.ClientID != clientID || row.RedirectURI != redirectURI {
			return ErrInvalid
		}
		if !verifyPKCE(codeVerifier, row.CodeChallenge, row.CodeChallengeMethod) {
			return ErrInvalid
		}
		return repo.requireGrantActive(ctx, row.UserID, clientID)
	})
	if errors.Is(err, credentialpause.ErrPaused) {
		return nil, err
	}
	if err != nil {
		return nil, ErrInvalid
	}
	return s.mintTokenPair(ctx, clientID, row.UserID, row.Scope, nil)
}

// ExchangeRefreshToken swaps a refresh token for a new pair (rotation
// per OAuth BCP). A reuse of an already-rotated refresh is treated
// as token theft: the entire chain is revoked.
func (s *Service) ExchangeRefreshToken(ctx context.Context, refresh, clientID string) (*TokenPair, error) {
	if !strings.HasPrefix(refresh, RefreshTokenPrefix) {
		return nil, ErrInvalid
	}
	row, err := s.repo.FindAnyTokenByHash(ctx, hashToken(refresh))
	if err != nil {
		return nil, ErrInvalid
	}
	if row.Kind != "refresh" || row.ClientID != clientID {
		return nil, ErrInvalid
	}
	// Detect replay: refresh already revoked or expired = treat as
	// theft, kill the descendant chain too.
	if row.RevokedAt != nil || time.Now().After(row.ExpiresAt) {
		_ = s.repo.RevokeChain(ctx, row.ID)
		return nil, ErrInvalid
	}
	if err := s.repo.requireGrantActive(ctx, row.UserID, clientID); err != nil {
		return nil, err
	}
	pair, err := s.mintTokenPair(ctx, clientID, row.UserID, row.Scope, &row.ID)
	if err != nil {
		return nil, err
	}
	// Redeeming a refresh is a use of the grant — a client that sits
	// idle between refreshes would otherwise look untouched. Stamped
	// before the revoke, and it outlives it: the grant views read
	// last_used_at across every token row, revoked ones included.
	_ = s.repo.MarkUsed(ctx, row.ID)
	// Revoke the spent refresh now that its successor exists.
	_ = s.repo.Revoke(ctx, row.ID)
	return pair, nil
}

// mintTokenPair generates a new access + refresh token, stores both
// hashed, and returns the plaintext pair.
func (s *Service) mintTokenPair(ctx context.Context, clientID, userID, scope string, parentRefreshID *string) (*TokenPair, error) {
	access, err := randomID(AccessTokenPrefix, 16)
	if err != nil {
		return nil, err
	}
	refresh, err := randomID(RefreshTokenPrefix, 32)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if err := s.repo.CreateToken(ctx, &entity.OAuthToken{
		TokenHash: hashToken(access),
		Kind:      "access",
		ClientID:  clientID,
		UserID:    userID,
		Scope:     scope,
		ExpiresAt: now.Add(AccessTokenTTL),
	}); err != nil {
		return nil, err
	}
	if err := s.repo.CreateToken(ctx, &entity.OAuthToken{
		TokenHash:     hashToken(refresh),
		Kind:          "refresh",
		ClientID:      clientID,
		UserID:        userID,
		Scope:         scope,
		ParentTokenID: parentRefreshID,
		ExpiresAt:     now.Add(RefreshTokenTTL),
	}); err != nil {
		return nil, err
	}
	return &TokenPair{
		AccessToken:    access,
		RefreshToken:   refresh,
		AccessExpires:  AccessTokenTTL,
		RefreshExpires: RefreshTokenTTL,
	}, nil
}

// ── Grants (user-facing dashboard) ───────────────────────────────────

// ListGrants returns every app the user has currently authorized.
// One row per client_id — the underlying access + refresh tokens are
// collapsed into a single Grant struct (defined in repo.go).
func (s *Service) ListGrants(ctx context.Context, userID string) ([]Grant, error) {
	return s.repo.ListGrantsByUser(ctx, userID)
}

// GrantStatus reports whether the user's grant for clientID is paused.
func (s *Service) GrantStatus(ctx context.Context, userID, clientID string) (credentialpause.Status, error) {
	return s.repo.GrantStatus(ctx, userID, clientID)
}

// ResumeForConsent clears a pause when the owner approves the app again on
// the consent page. A fresh sign-in plus an explicit approval is a stronger
// signal than the dashboard Resume button, so it is not refused. It is a
// no-op when the grant is active or does not exist.
func (s *Service) ResumeForConsent(ctx context.Context, userID, clientID string) error {
	status, err := s.repo.GrantStatus(ctx, userID, clientID)
	if err != nil || status == "" {
		return err
	}
	return s.repo.SetGrantPaused(ctx, userID, clientID, false)
}

// SetGrantPaused pauses or resumes the user's grant without rotating credentials.
func (s *Service) SetGrantPaused(ctx context.Context, userID, clientID string, paused bool) error {
	return s.repo.SetGrantPaused(ctx, userID, clientID, paused)
}

// RevokeGrant disconnects a client from the user's account by
// revoking every active token they hold for that client. The next
// /mcp call from that client lands on a 401 with the standard
// WWW-Authenticate challenge so it can re-run the OAuth dance.
//
// Returns no error when the user has no active tokens for the
// client — disconnect is idempotent.
func (s *Service) RevokeGrant(ctx context.Context, userID, clientID string) error {
	if userID == "" || clientID == "" {
		return errors.New("user_id and client_id required")
	}
	return s.repo.RevokeAllForUserClient(ctx, userID, clientID)
}

// ListAllGrants returns active (user, client) grants across every
// user. Admin-only — drives /admin/connections.
func (s *Service) ListAllGrants(ctx context.Context) ([]AdminGrant, error) {
	return s.repo.ListAllGrants(ctx)
}

// Authenticate validates an access token presented in the
// Authorization: Bearer header and returns the owning user_id.
// Mirrors accesstoken.Service.Authenticate so the MCP middleware can
// hand off identical-shaped calls.
func (s *Service) Authenticate(ctx context.Context, plain string) (string, error) {
	row, err := s.AuthenticateToken(ctx, plain)
	if err != nil {
		return "", err
	}
	return row.UserID, nil
}

// AuthenticateToken returns the verified row for binding short-lived transports.
func (s *Service) AuthenticateToken(ctx context.Context, plain string) (*entity.OAuthToken, error) {
	if !strings.HasPrefix(plain, AccessTokenPrefix) {
		return nil, ErrInvalid
	}
	row, err := s.repo.FindActiveTokenByHash(ctx, hashToken(plain))
	if err != nil {
		return nil, ErrInvalid
	}
	return s.activeAccessToken(ctx, row)
}

// Revalidate checks the exact access token, including its grant and expiry.
func (s *Service) Revalidate(ctx context.Context, id, userID string) error {
	var row entity.OAuthToken
	err := s.repo.db.WithContext(ctx).Where("id = ? AND user_id = ? AND revoked_at IS NULL AND expires_at > ?", id, userID, time.Now()).First(&row).Error
	if err != nil {
		return ErrInvalid
	}
	_, err = s.activeAccessToken(ctx, &row)
	return err
}

func (s *Service) activeAccessToken(ctx context.Context, row *entity.OAuthToken) (*entity.OAuthToken, error) {
	if row.Kind != "access" {
		return nil, ErrInvalid
	}
	if err := s.repo.requireGrantNotPaused(ctx, row.UserID, row.ClientID); err != nil {
		return nil, err
	}
	_ = s.repo.MarkUsed(ctx, row.ID)
	return row, nil
}

// ── Hashing / random helpers ─────────────────────────────────────────

func hashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomID(prefix string, nBytes int) (string, error) {
	suffix, err := randomHex(nBytes)
	if err != nil {
		return "", err
	}
	return prefix + suffix, nil
}

// verifyPKCE checks code_verifier against the stored code_challenge
// per RFC 7636. Only "S256" is accepted (OAuth 2.1 forbids "plain").
func verifyPKCE(verifier, challenge, method string) bool {
	if method != "S256" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return got == challenge
}

// encodeRedirectURIs / decodeRedirectURIs use a tab separator instead
// of JSON to keep the column human-readable in psql for ops debugging.
// Tabs are forbidden in URIs by RFC 3986.
func encodeRedirectURIs(uris []string) string {
	return strings.Join(uris, "\t")
}

func decodeRedirectURIs(raw string) []string {
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "\t")
}
