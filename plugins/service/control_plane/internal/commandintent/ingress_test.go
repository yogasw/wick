package commandintent

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testAccessToken(t *testing.T, k *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "approval-key"})
	body, _ := json.Marshal(claims)
	left := rawURL.EncodeToString(header) + "." + rawURL.EncodeToString(body)
	sum := sha256.Sum256([]byte(left))
	sig, e := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if e != nil {
		t.Fatal(e)
	}
	return left + "." + rawURL.EncodeToString(sig)
}

func TestIsolatedIngressRequiresIndependentAccessAndExactProposal(t *testing.T) {
	f := fresh(t)
	base, _ := f.open(t)
	pub, sk, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	receipt, e := OpenReceiptAuthority(f.ctx, base, sk)
	if e != nil {
		t.Fatal(e)
	}
	access, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	issuer := "https://approval-fixture.cloudflareaccess.com"
	audience := "separate-approval-fixture-app"
	now := f.at.Unix()
	claims := map[string]any{"iss": issuer, "sub": f.cfg.Owner.Subject, "aud": []string{audience}, "type": "app", "iat": now - 10, "exp": now + 65}
	resolveCalls := 0
	h, e := NewApprovalIngress(receipt, ApprovalAccessTrust{Issuer: issuer, Audience: audience, MaxAge: time.Minute,
		ResolvePinnedKey: func(_ context.Context, kid string) (*rsa.PublicKey, error) {
			if kid != "approval-key" {
				return nil, ErrDenied
			}
			return &access.PublicKey, nil
		}},
		func(_ context.Context, owner Owner, id string) (Action, error) {
			resolveCalls++
			if owner != f.cfg.Owner || id != f.action.ID {
				return Action{}, ErrDenied
			}
			return f.action, nil
		})
	if e != nil {
		t.Fatal(e)
	}
	h.now = func() time.Time { return f.at }
	call := func(path, token, origin string, obj any) *httptest.ResponseRecorder {
		p, e := json.Marshal(obj)
		if e != nil {
			t.Fatal(e)
		}
		r := httptest.NewRequest(http.MethodPost, ownerApprovalBase+path, bytes.NewReader(p))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(accessHeader, token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	data := map[string]string{"proposal_id": f.action.ID}
	token := testAccessToken(t, access, claims)
	if w := call("challenge", token, "https://other.example.test", data); w.Code != 403 || resolveCalls != 0 {
		t.Fatal("origin not rejected", w.Code)
	}
	claims["aud"] = []string{"registry-fixture-app"}
	if w := call("challenge", testAccessToken(t, access, claims), f.cfg.Origin, data); w.Code != 403 || resolveCalls != 0 {
		t.Fatal("wrong audience reached resolver", w.Code)
	}
	claims["aud"] = []string{audience}
	claims["iat"] = now - 100
	if w := call("challenge", testAccessToken(t, access, claims), f.cfg.Origin, data); w.Code != 401 || resolveCalls != 0 {
		t.Fatal("old session reached resolver or was not asked to sign in again", w.Code)
	}
	forged := testAccessToken(t, access, claims)
	if w := call("challenge", forged[:len(forged)-4]+"AAAA", f.cfg.Origin, data); w.Code != 403 {
		t.Fatal("a stale token with a bad signature must stay a plain refusal", w.Code)
	}
	if w := call("challenge", token, f.cfg.Origin, map[string]string{"proposal_id": f.action.ID, "owner": "not-authoritative"}); w.Code != 400 || resolveCalls != 0 {
		t.Fatal("request owner accepted", w.Code)
	}
	w := call("challenge", token, f.cfg.Origin, data)
	var challenge Challenge
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &challenge) != nil || challenge.ID == "" {
		t.Fatalf("issue: %d", w.Code)
	}
	p := f.proof(t, challenge, 1)
	proof := map[string]any{"proposal_id": f.action.ID, "challenge_id": challenge.ID, "assertion": map[string][]byte{
		"credential_id": p.CredentialID, "user_handle": p.UserHandle, "client_data": p.ClientData, "authenticator_data": p.AuthenticatorData, "signature": p.Signature}}
	w = call("consume", token, f.cfg.Origin, proof)
	var signed SignedReceipt
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &signed) != nil || VerifySignedReceipt(pub, f.at, f.cfg.Owner, f.action, signed) != nil {
		t.Fatalf("consume: %d", w.Code)
	}
	if w = call("consume", token, f.cfg.Origin, proof); w.Code != 403 {
		t.Fatal("receipt issued twice", w.Code)
	}
	w = call("receipt", token, f.cfg.Origin, map[string]string{"proposal_id": f.action.ID, "challenge_id": challenge.ID})
	var replay SignedReceipt
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &replay) != nil || !bytes.Equal(signed.Signature, replay.Signature) {
		t.Fatal("readback", w.Code)
	}
	f.at = f.at.Add(2 * time.Minute)
	if w = call("receipt", token, f.cfg.Origin, map[string]string{"proposal_id": f.action.ID, "challenge_id": challenge.ID}); w.Code != 401 {
		t.Fatal("stale session readback", w.Code)
	}
	if _, e = NewApprovalIngress(receipt, ApprovalAccessTrust{Issuer: "https://approval.example.test", Audience: audience, MaxAge: time.Minute}, nil); !errors.Is(e, ErrDenied) {
		t.Fatal("unprovisioned route installed")
	}
}
