package sso

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestCloudflareJWTVerification(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://example.cloudflareaccess.com"
	audience := strings.Repeat("a", 64)
	keys := []accessKey{{ID: "key", Type: "RSA", Algorithm: "RS256", N: base64.RawURLEncoding.EncodeToString(key.N.Bytes()), E: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}
	now := time.Now()
	for _, tc := range []struct {
		name   string
		mutate func(jwt.MapClaims)
		kid    string
		want   bool
	}{
		{name: "valid", kid: "key", want: true},
		{name: "wrong issuer", kid: "key", mutate: func(c jwt.MapClaims) { c["iss"] = "https://other.cloudflareaccess.com" }},
		{name: "wrong audience", kid: "key", mutate: func(c jwt.MapClaims) { c["aud"] = []string{"other"} }},
		{name: "expired", kid: "key", mutate: func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Minute).Unix() }},
		{name: "future nbf", kid: "key", mutate: func(c jwt.MapClaims) { c["nbf"] = now.Add(time.Minute).Unix() }},
		{name: "missing expiration", kid: "key", mutate: func(c jwt.MapClaims) { delete(c, "exp") }},
		{name: "missing email", kid: "key", mutate: func(c jwt.MapClaims) { delete(c, "email") }},
		{name: "service token", kid: "key", mutate: func(c jwt.MapClaims) { c["type"] = "service" }},
		{name: "unknown key", kid: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := jwt.MapClaims{"iss": issuer, "aud": []string{audience}, "exp": now.Add(time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(), "sub": "user", "email": "USER@example.com", "type": "app"}
			if tc.mutate != nil {
				tc.mutate(c)
			}
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
			token.Header["kid"] = tc.kid
			raw, err := token.SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			identity, err := verifyAccessJWT(raw, issuer, audience, keys)
			if (err == nil) != tc.want {
				t.Fatalf("valid = %v, error = %v", err == nil, err)
			}
			if tc.want && identity.Email != "user@example.com" {
				t.Fatalf("email=%q", identity.Email)
			}
		})
	}
	forged := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iss": issuer, "aud": audience, "exp": now.Add(time.Minute).Unix(), "sub": "user", "email": "user@example.com", "type": "app"})
	forged.Header["kid"] = "key"
	raw, err := forged.SignedString([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyAccessJWT(raw, issuer, audience, keys); err == nil {
		t.Fatal("accepted non-RS256 signature")
	}
}

func TestCloudflareTeamValidation(t *testing.T) {
	for _, invalid := range []string{"http://team.cloudflareaccess.com", "https://team.cloudflareaccess.com.evil.test", "https://team.cloudflareaccess.com/path", "https://team.cloudflareaccess.com@evil.test", "https://team.cloudflareaccess.com:80"} {
		if validCloudflareTeam(invalid) {
			t.Fatalf("accepted %s", invalid)
		}
	}
	if !validCloudflareTeam("https://team.cloudflareaccess.com") {
		t.Fatal("rejected team")
	}
}
