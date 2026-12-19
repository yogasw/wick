package portability

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestVerifyOIDCReauthorizationTrustedSignedAccount(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	expected := OIDCReauthorizationExpected{Issuer: "https://issuer.example", Subject: "stored-subject", ClientID: "stored-client", Nonce: "server-random-nonce"}
	const access = "synthetic-provider-access"
	sum := sha256.Sum256([]byte(access))
	registered := jwt.RegisteredClaims{
		Issuer: expected.Issuer, Subject: expected.Subject, Audience: jwt.ClaimStrings{expected.ClientID},
		IssuedAt: jwt.NewNumericDate(now.Add(-time.Second)), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
	}
	base := oidcRecoveryClaims{RegisteredClaims: registered, Nonce: expected.Nonce, AccessTokenHash: base64.RawURLEncoding.EncodeToString(sum[:16])}
	resolve := func(_ context.Context, issuer, kid string) (*rsa.PublicKey, error) {
		if issuer != expected.Issuer || kid != "trusted-key" {
			return nil, ErrOIDCReauthorizationProof
		}
		return &key.PublicKey, nil
	}
	sign := func(claims oidcRecoveryClaims, kid string) string {
		t.Helper()
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		token.Header["kid"] = kid
		s, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	proof, err := VerifyOIDCReauthorization(ctx, now, expected, sign(base, "trusted-key"), access, resolve)
	if err != nil || proof.Subject != expected.Subject || !proof.AccessTokenBound {
		t.Fatalf("trusted signed proof not accepted: %v", err)
	}
	ahead := base
	ahead.IssuedAt = jwt.NewNumericDate(now.Add(10 * time.Second))
	if _, err := VerifyOIDCReauthorization(ctx, now, expected, sign(ahead, "trusted-key"), access, resolve); err != nil {
		t.Fatalf("provider clock a few seconds ahead must be tolerated: %v", err)
	}
	identityOnly := base
	identityOnly.AccessTokenHash = ""
	if got, err := VerifyOIDCReauthorization(ctx, now, expected, sign(identityOnly, "trusted-key"), "", resolve); err != nil || got.AccessTokenBound {
		t.Fatalf("identity-only proof conferred access-token authority: %v", err)
	}
	for _, tc := range []struct {
		name        string
		change      func(*oidcRecoveryClaims)
		kid, access string
	}{
		{name: "different subject", change: func(c *oidcRecoveryClaims) { c.Subject = "other" }},
		{name: "issuer mismatch", change: func(c *oidcRecoveryClaims) { c.Issuer = "https://other.example" }},
		{name: "audience mismatch", change: func(c *oidcRecoveryClaims) { c.Audience = jwt.ClaimStrings{"other"} }},
		{name: "multiple audiences not supported", change: func(c *oidcRecoveryClaims) { c.Audience = jwt.ClaimStrings{expected.ClientID, "other"} }},
		{name: "authorized party mismatch", change: func(c *oidcRecoveryClaims) { c.AuthorizedParty = "other" }},
		{name: "nonce mismatch", change: func(c *oidcRecoveryClaims) { c.Nonce = "" }},
		{name: "expired", change: func(c *oidcRecoveryClaims) { c.ExpiresAt = jwt.NewNumericDate(now) }},
		{name: "missing iat", change: func(c *oidcRecoveryClaims) { c.IssuedAt = nil }},
		{name: "stale iat", change: func(c *oidcRecoveryClaims) { c.IssuedAt = jwt.NewNumericDate(now.Add(-6 * time.Minute)) }},
		{name: "iat beyond clock skew", change: func(c *oidcRecoveryClaims) { c.IssuedAt = jwt.NewNumericDate(now.Add(oidcClockSkew + time.Minute)) }},
		{name: "unknown key", kid: "unknown-key"},
		{name: "no access binding", change: func(c *oidcRecoveryClaims) { c.AccessTokenHash = "" }},
		{name: "different access token", access: "other-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := base
			if tc.change != nil {
				tc.change(&claims)
			}
			kid, token := tc.kid, tc.access
			if kid == "" {
				kid = "trusted-key"
			}
			if token == "" {
				token = access
			}
			got, err := VerifyOIDCReauthorization(ctx, now, expected, sign(claims, kid), token, resolve)
			if !errors.Is(err, ErrOIDCReauthorizationProof) || got != (VerifiedOIDCIdentity{}) {
				t.Fatalf("invalid proof exposed identity: %v", err)
			}
		})
	}
}
