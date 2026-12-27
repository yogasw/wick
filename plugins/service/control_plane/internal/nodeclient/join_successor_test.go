package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func signJoinSuccessorFixture(t *testing.T, b JoinSuccessorBody, k *ecdsa.PrivateKey) SignedJoinSuccessor {
	t.Helper()
	raw, _ := json.Marshal(b)
	sum := sha256.Sum256(append([]byte(joinSuccessorDomain), raw...))
	r, s, e := ecdsa.Sign(rand.Reader, k, sum[:])
	if e != nil {
		t.Fatal(e)
	}
	wire := make([]byte, 64)
	r.FillBytes(wire[:32])
	s.FillBytes(wire[32:])
	return SignedJoinSuccessor{b, base64.RawURLEncoding.EncodeToString(wire)}
}
func TestJoinSuccessorIndependentSignedScope(t *testing.T) {
	now := time.Now()
	key := newKey(t)
	h := func(v string) string { return strings.Repeat(v, 64) }
	old := signJoinFixture(t, JoinDecision{Workspace: "lab", SourceNode: "source", Dataset: "all", Strategy: "logical-merge", ManifestDigest: h("a"), ReceiptDigest: h("b"), Generation: 1, KeyEpoch: 1, GraphID: h("c"), TicketHash: tokenOfByte(2), ExpiresAt: now.Add(-time.Hour).UnixMilli()}, key)
	d := old
	d.TicketHash = tokenOfByte(3)
	d.ManifestDigest = h("d")
	d.ReceiptDigest = h("e")
	d.KeyEpoch = 2
	d.ExpiresAt = now.Add(4 * time.Minute).UnixMilli()
	d = signJoinFixture(t, d, key)
	hint := JoinSuccessorHint{old.TicketHash, d.TicketHash}
	b := JoinSuccessorBody{Version: 1, Audience: "wick-control-plane-join-successor-v1", Workspace: "lab",
		GraphID: old.GraphID, SourceNode: "source", RecipientNode: "recipient", RecipientFingerprint: tokenOfByte(6),
		RecoveryFingerprint: h("1"), OldTicketHash: old.TicketHash, OldDecisionSignature: old.Signature, Decision: d,
		PolicyEpoch: 2, SourceRecoveryFingerprint: h("2"), WorkspaceRecoveryFingerprint: h("3"),
		WorkspaceRecoveryEnvelopeSHA256: h("4"), WorkspaceRecoveryKeyID: "rb-data-" + h("5"),
		RestoreExpiresAt: now.Add(4*time.Hour - time.Minute).UnixMilli(), IssuedAt: now.UnixMilli(),
		ExpiresAt: now.Add(30 * time.Minute).UnixMilli()}
	p := signJoinSuccessorFixture(t, b, key)
	verify := func(p SignedJoinSuccessor, hint JoinSuccessorHint, node, fp, recovery string, at time.Time) error {
		return VerifyJoinSuccessor(p, &key.PublicKey, old, hint, node, fp, recovery, at)
	}
	if e := verify(p, hint, "recipient", b.RecipientFingerprint, b.RecoveryFingerprint, now); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []struct{ node, fp, recovery string }{{"source", b.RecipientFingerprint, b.RecoveryFingerprint}, {"recipient", tokenOfByte(7), b.RecoveryFingerprint}, {"recipient", b.RecipientFingerprint, h("9")}} {
		if e := verify(p, hint, bad.node, bad.fp, bad.recovery, now); e == nil {
			t.Fatal("wrong recipient accepted")
		}
	}
	if e := verify(p, JoinSuccessorHint{old.TicketHash, tokenOfByte(8)}, "recipient", b.RecipientFingerprint, b.RecoveryFingerprint, now); e == nil {
		t.Fatal("wrong ticket accepted")
	}
	bad := p
	bad.Body.Decision.ManifestDigest = h("f")
	if e := verify(bad, hint, "recipient", b.RecipientFingerprint, b.RecoveryFingerprint, now); e == nil {
		t.Fatal("forged digest accepted")
	}
	if e := verify(p, hint, "recipient", b.RecipientFingerprint, b.RecoveryFingerprint, now.Add(31*time.Minute)); e == nil {
		t.Fatal("expired handoff accepted")
	}
	i := JoinRestoreIntent{Workspace: b.Workspace, GraphID: b.GraphID, TicketHash: d.TicketHash, SourceNode: b.SourceNode,
		RecipientNode: b.RecipientNode, SourceRecoveryFingerprint: b.SourceRecoveryFingerprint,
		RecipientFingerprint: b.RecipientFingerprint, RecipientRecoveryFingerprint: b.RecoveryFingerprint, Dataset: d.Dataset,
		ManifestDigest: d.ManifestDigest, ReceiptDigest: d.ReceiptDigest, Generation: d.Generation, KeyEpoch: d.KeyEpoch,
		PolicyEpoch: b.PolicyEpoch, ExpiresAt: b.RestoreExpiresAt, WorkspaceRecoveryFingerprint: b.WorkspaceRecoveryFingerprint,
		WorkspaceRecoveryEnvelopeSHA256: b.WorkspaceRecoveryEnvelopeSHA256, WorkspaceRecoveryKeyID: b.WorkspaceRecoveryKeyID}
	if !p.MatchesRestoreIntent(i) {
		t.Fatal("exact approved restore intent rejected")
	}
	i.TicketHash = old.TicketHash
	if p.MatchesRestoreIntent(i) {
		t.Fatal("old ticket permit accepted")
	}
	i.TicketHash = d.TicketHash
	i.WorkspaceRecoveryEnvelopeSHA256 = h("9")
	if p.MatchesRestoreIntent(i) {
		t.Fatal("foreign workspace envelope accepted")
	}
}

func TestJoinSuccessorExactProofRoutes(t *testing.T) {
	device := newKey(t)
	fp, _ := Fingerprint(&device.PublicKey)
	tok := tokenOfByte(8)
	hint := JoinSuccessorHint{tokenOfByte(1), tokenOfByte(2)}
	sequence := uint64(0)
	denied := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i, e := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Join-Intent"))
		cred, e2 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Join-Credential"))
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if e != nil || e2 != nil || json.Unmarshal(cred, &c) != nil || c.NodeID != "recipient" || c.Token != tok || c.Sequence != sequence+1 {
			t.Error("bad enrolled proof")
			w.WriteHeader(403)
			return
		}
		sum := sha256.Sum256(deviceProofInput(testWorkspace, "recipient", syncProofPath, tok, c.Sequence, i))
		wire, e := base64.RawURLEncoding.DecodeString(c.Proof)
		if e != nil || len(wire) != 64 || !ecdsa.Verify(&device.PublicKey, sum[:], new(big.Int).SetBytes(wire[:32]), new(big.Int).SetBytes(wire[32:])) {
			t.Error("bad proof signature")
			w.WriteHeader(403)
			return
		}
		sequence = c.Sequence
		action := ""
		var reply any
		switch r.URL.Path {
		case "/v1/database-join/successor":
			action = "successor"
			reply = map[string]any{"successor": nil}
		case "/v1/database-join/recipient":
			action = "recipient"
			reply = map[string]any{"challenge": nil}
		default:
			t.Error("unexpected route")
			w.WriteHeader(403)
			return
		}
		want, _ := json.Marshal(logicalIntent{"join_challenge_" + action, testWorkspace, "recipient", hint.NewTicketHash})
		if !bytes.Equal(want, i) {
			t.Error("not exact successor ticket proof")
			w.WriteHeader(403)
			return
		}
		if denied {
			w.WriteHeader(403)
			return
		}
		jsonReply(w, 200, reply)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, e := New(server.URL, testWorkspace, roots, device)
	if e != nil {
		t.Fatal(e)
	}
	s := &Session{client: client, nodeID: "recipient", fingerprint: fp, platform: "linux", token: tok, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	if p, e := s.ReadJoinSuccessor(t.Context(), hint); e != nil || p != nil {
		t.Fatal("authoritative absent successor failed", e)
	}
	if p, e := s.PollJoinRecipientChallengeForTicket(t.Context(), hint.NewTicketHash); e != nil || p != nil {
		t.Fatal("exact absent challenge failed", e)
	}
	denied = true
	if p, e := s.ReadJoinSuccessor(t.Context(), hint); e == nil || p != nil {
		t.Fatal("revoked successor accepted")
	}
	before := sequence
	if _, e := s.ReadJoinSuccessor(t.Context(), JoinSuccessorHint{"bad", "bad"}); e == nil || sequence != before {
		t.Fatal("invalid hint polled")
	}
	if _, e := s.PollJoinRecipientChallengeForTicket(t.Context(), "next"); e == nil || sequence != before {
		t.Fatal("generic idle fallback accepted")
	}
}
