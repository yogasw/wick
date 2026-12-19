package commandintent

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

type jwksFixtureTransport func(*http.Request) (*http.Response, error)

func (f jwksFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestApprovalJWKSFixedIssuerRefreshAndExpiry(t *testing.T) {
	issuer := "https://owner-fixture.cloudflareaccess.com"
	j, e := NewApprovalJWKS(issuer)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = NewApprovalJWKS("https://owner-fixture.cloudflareaccess.com.example.test"); !errors.Is(e, ErrDenied) {
		t.Fatal("bad issuer")
	}
	k, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	record := map[string]string{"kid": "owner-key", "kty": "RSA", "alg": "RS256", "use": "sig", "n": rawURL.EncodeToString(k.N.Bytes()), "e": rawURL.EncodeToString(big.NewInt(int64(k.E)).Bytes())}
	wire, e := json.Marshal(map[string]any{"keys": []any{record}})
	if e != nil {
		t.Fatal(e)
	}
	now := time.Unix(1700000000, 0)
	j.now = func() time.Time { return now }
	calls, status := 0, http.StatusOK
	j.fetch.Transport = jwksFixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != issuer+approvalJWKSPath || r.Method != "GET" || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected JWKS call", r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(wire))), Header: make(http.Header), Request: r}, nil
	})
	ctx := context.Background()
	got, e := j.Resolve(ctx, "owner-key")
	if e != nil || got.N.Cmp(k.N) != 0 || calls != 1 {
		t.Fatal("first key", e, calls)
	}
	got.N.SetInt64(7)
	got, e = j.Resolve(ctx, "owner-key")
	if e != nil || got.N.Cmp(k.N) != 0 || calls != 1 {
		t.Fatal("cache mutation", e, calls)
	}
	if _, e = j.Resolve(ctx, "unknown"); !errors.Is(e, ErrDenied) || calls != 1 {
		t.Fatal("unbounded miss", e, calls)
	}
	now = now.Add(approvalKeyTTL + time.Second)
	status = 503
	if _, e = j.Resolve(ctx, "owner-key"); !errors.Is(e, ErrDenied) || calls != 2 {
		t.Fatal("stale fallback", e, calls)
	}
	status = 200
	now = now.Add(approvalRefreshFloor + time.Second)
	record["kid"] = "rotated-owner-key"
	wire, _ = json.Marshal(map[string]any{"keys": []any{record}})
	if _, e = j.Resolve(ctx, "rotated-owner-key"); e != nil || calls != 3 {
		t.Fatal("rotation", e, calls)
	}
	if _, e = j.Resolve(ctx, "owner-key"); !errors.Is(e, ErrDenied) || calls != 3 {
		t.Fatal("old key after rotation", e, calls)
	}
}
