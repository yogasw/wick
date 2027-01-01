package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/credentialpause"
	"github.com/yogasw/wick/internal/entity"
)

func TestGrantPauseBlocksAccessAndRefreshUntilResumed(t *testing.T) {
	ctx := context.Background()
	r := newGrantTestRepo(t)
	s := NewService(r, "")
	const clientID = "wick_app_test"
	owner := &entity.User{ID: "owner", Name: "Owner", Email: "owner@example.test"}
	other := &entity.User{ID: "other", Name: "Other", Email: "other@example.test"}
	for _, user := range []*entity.User{owner, other} {
		if err := r.db.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	pair, err := s.mintTokenPair(ctx, clientID, owner.ID, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	otherPair, err := s.mintTokenPair(ctx, clientID, other.ID, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrantPaused(ctx, "unknown-owner", clientID, true); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("pause without ownership: %v", err)
	}

	const verifier = "test-verifier"
	challenge := sha256.Sum256([]byte(verifier))
	const redirect = "https://client.example.test/callback"
	code, err := s.IssueAuthCode(ctx, IssueAuthCodeParams{
		UserID: owner.ID, ClientID: clientID, RedirectURI: redirect,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(challenge[:]), CodeChallengeMethod: "S256",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrantPaused(ctx, owner.ID, clientID, true); err != nil {
		t.Fatal(err)
	}
	grants, err := s.ListGrants(ctx, owner.ID)
	if err != nil || len(grants) != 1 || grants[0].PausedAt == nil {
		t.Fatalf("paused grant must remain listed: %+v, %v", grants, err)
	}
	if _, err := s.Authenticate(ctx, pair.AccessToken); !errors.Is(err, credentialpause.ErrPaused) {
		t.Fatalf("authenticate paused grant: %v", err)
	}
	if _, err := s.Authenticate(ctx, otherPair.AccessToken); err != nil {
		t.Fatalf("same client for another account should still work: %v", err)
	}
	if _, err := s.ExchangeAuthCode(ctx, code, clientID, redirect, "incorrect"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad verifier should get the generic error: %v", err)
	}
	if _, err := s.ExchangeAuthCode(ctx, code, clientID, redirect, verifier); !errors.Is(err, credentialpause.ErrPaused) {
		t.Fatalf("exchange paused code: %v", err)
	}
	form := url.Values{"refresh_token": {pair.RefreshToken}, "client_id": {clientID}}
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	NewHandler(s, nil).tokenRefresh(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "/profile/connections") ||
		!strings.Contains(rec.Body.String(), "credential_paused") || strings.Contains(rec.Body.String(), pair.RefreshToken) {
		t.Fatalf("paused refresh response: %d %s", rec.Code, rec.Body.String())
	}

	if err := s.SetGrantPaused(ctx, owner.ID, clientID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, pair.AccessToken); err != nil {
		t.Fatalf("same access token after Resume: %v", err)
	}
	if _, err := s.ExchangeRefreshToken(ctx, pair.RefreshToken, clientID); err != nil {
		t.Fatalf("same refresh token after Resume: %v", err)
	}
	if _, err := s.ExchangeAuthCode(ctx, code, clientID, redirect, verifier); err != nil {
		t.Fatalf("same code after Resume: %v", err)
	}
	if err := s.SetGrantPaused(ctx, owner.ID, clientID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeGrant(ctx, owner.ID, clientID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrantPaused(ctx, owner.ID, clientID, false); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("resume disconnected grant: %v", err)
	}
	if _, err := s.Authenticate(ctx, pair.AccessToken); !errors.Is(err, ErrInvalid) {
		t.Fatalf("disconnected access token should get the generic error: %v", err)
	}
}

func TestIdleGrantUsesLastActivityAndProfilePeriod(t *testing.T) {
	ctx := context.Background()
	r := newGrantTestRepo(t)
	s := NewService(r, "")
	owner := &entity.User{ID: "owner", Name: "Owner", Email: "owner@example.test"}
	if err := r.db.Create(owner).Error; err != nil {
		t.Fatal(err)
	}
	const clientID = "wick_app_test"
	const refresh = RefreshTokenPrefix + "idle"
	mustCreateToken(t, r, &entity.OAuthToken{
		UserID: owner.ID, ClientID: clientID, Kind: "refresh", TokenHash: hashToken(refresh),
		CreatedAt: time.Now().Add(-8 * 24 * time.Hour), ExpiresAt: time.Now().Add(RefreshTokenTTL),
	})
	if _, err := s.ExchangeRefreshToken(ctx, refresh, clientID); !errors.Is(err, credentialpause.ErrPaused) {
		t.Fatalf("default idle grant: %v", err)
	}
	if err := r.db.Model(owner).Update("credential_idle_days", 10).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExchangeRefreshToken(ctx, refresh, clientID); err != nil {
		t.Fatalf("configured 10-day period: %v", err)
	}
}

func TestConsentResumesPausedGrant(t *testing.T) {
	ctx := context.Background()
	r := newGrantTestRepo(t)
	s := NewService(r, "")
	owner := &entity.User{ID: "owner", Name: "Owner", Email: "owner@example.test"}
	if err := r.db.Create(owner).Error; err != nil {
		t.Fatal(err)
	}
	const clientID = "wick_app_test"
	if err := s.ResumeForConsent(ctx, owner.ID, clientID); err != nil {
		t.Fatalf("no grant yet must be a no-op: %v", err)
	}
	const refresh = RefreshTokenPrefix + "idle-consent"
	mustCreateToken(t, r, &entity.OAuthToken{
		UserID: owner.ID, ClientID: clientID, Kind: "refresh", TokenHash: hashToken(refresh),
		CreatedAt: time.Now().Add(-8 * 24 * time.Hour), ExpiresAt: time.Now().Add(RefreshTokenTTL),
	})
	if status, err := s.GrantStatus(ctx, owner.ID, clientID); err != nil || status != credentialpause.Idle {
		t.Fatalf("idle grant status: %q, %v", status, err)
	}
	if err := s.ResumeForConsent(ctx, owner.ID, clientID); err != nil {
		t.Fatal(err)
	}
	if status, err := s.GrantStatus(ctx, owner.ID, clientID); err != nil || status != "" {
		t.Fatalf("approval must resume the idle grant: %q, %v", status, err)
	}

	if err := s.SetGrantPaused(ctx, owner.ID, clientID, true); err != nil {
		t.Fatal(err)
	}
	const verifier = "consent-verifier"
	challenge := sha256.Sum256([]byte(verifier))
	params := IssueAuthCodeParams{
		UserID: owner.ID, ClientID: clientID, RedirectURI: "https://client.example.test/callback",
		CodeChallenge: base64.RawURLEncoding.EncodeToString(challenge[:]), CodeChallengeMethod: "S256",
	}
	if _, err := s.IssueAuthCode(ctx, params); !errors.Is(err, credentialpause.ErrPaused) {
		t.Fatalf("paused grant must not get a code without approval: %v", err)
	}
	if err := s.ResumeForConsent(ctx, owner.ID, clientID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueAuthCode(ctx, params); err != nil {
		t.Fatalf("approval must resume a manual pause: %v", err)
	}
}
