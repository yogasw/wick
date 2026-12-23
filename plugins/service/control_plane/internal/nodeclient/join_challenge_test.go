package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func signJoinFixture(t *testing.T, d JoinDecision, key *ecdsa.PrivateKey) JoinDecision {
	t.Helper()
	raw, err := json.Marshal([]any{"wick-database-join-v1", d.Workspace, d.SourceNode, d.Dataset, d.Strategy, d.GraphID, d.TicketHash, d.ExpiresAt, d.ManifestDigest, d.ReceiptDigest, d.Generation, d.KeyEpoch})
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(raw)
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	r.FillBytes(b[:32])
	s.FillBytes(b[32:])
	d.Signature = base64.RawURLEncoding.EncodeToString(b)
	return d
}
func TestJoinRecoveryPossessionProofAcrossSeparateDevices(t *testing.T) {
	now := time.Now()
	authority := newKey(t)
	sourceKey := newKey(t)
	receiverKey := newKey(t)
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	wrong, _ := hpke.MLKEM768X25519().GenerateKey()
	decision := signJoinFixture(t, JoinDecision{Workspace: testWorkspace, SourceNode: "kilo", Dataset: "database", Strategy: "logical-merge", GraphID: strings.Repeat("a", 64), TicketHash: tokenOfByte(8), ManifestDigest: strings.Repeat("b", 64), ReceiptDigest: strings.Repeat("c", 64), Generation: 1, KeyEpoch: 1, ExpiresAt: now.Add(-time.Minute).UnixMilli()}, authority)
	scope := JoinChallengeScope{Workspace: testWorkspace, GraphID: decision.GraphID, TicketHash: decision.TicketHash, SourceNode: "kilo", RecipientNode: "termux", RecoveryFingerprint: joinDigest(recovery.PublicKey().Bytes()), ReceiptDigest: decision.ReceiptDigest, ChallengeID: "12345678-1234-4321-8234-123456789abc", ExpiresAt: now.Add(4 * time.Minute).UnixMilli()}
	challenge := JoinSourceChallenge{Scope: scope, Decision: decision, RecipientPublic: base64.RawURLEncoding.EncodeToString(recovery.PublicKey().Bytes())}
	policy := func(_ context.Context, d JoinDecision, s JoinChallengeScope) error {
		if d != decision || s != scope {
			return errJoinProof
		}
		return nil
	}
	offer, err := CreateJoinChallengeOffer(t.Context(), challenge, &authority.PublicKey, now, policy)
	if err != nil {
		t.Fatal(err)
	}
	rec := JoinRecipientChallenge{scope, decision, offer.Ciphertext}
	answer, err := AnswerJoinChallenge(t.Context(), rec, &authority.PublicKey, now, recovery, policy)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(answer.Response)
	if joinDigest(raw) != offer.ResponseSHA256 || len(raw) != 32 || strings.Contains(offer.Ciphertext, answer.Response) {
		t.Fatal("invalid recovery proof")
	}
	if _, err = AnswerJoinChallenge(t.Context(), rec, &authority.PublicKey, now, wrong, policy); err == nil {
		t.Fatal("wrong recovery key accepted")
	}
	bad := rec
	bad.Scope.RecipientNode = "other"
	if _, err = AnswerJoinChallenge(t.Context(), bad, &authority.PublicKey, now, recovery, policy); err == nil {
		t.Fatal("wrong recipient accepted")
	}
	bad = rec
	bad.Ciphertext = base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3})
	if _, err = AnswerJoinChallenge(t.Context(), bad, &authority.PublicKey, now, recovery, policy); err == nil {
		t.Fatal("tamper accepted")
	}
	if _, err = AnswerJoinChallenge(t.Context(), rec, &authority.PublicKey, now.Add(5*time.Minute), recovery, policy); err == nil {
		t.Fatal("expired challenge accepted")
	}
	keys := map[string]*ecdsa.PrivateKey{"kilo": sourceKey, "termux": receiverKey}
	tokens := map[string]string{"kilo": tokenOfByte(5), "termux": tokenOfByte(6)}
	seq := map[string]uint64{}
	var stored *JoinChallengeOffer
	verified := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Join-Intent"))
		cred, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Join-Credential"))
		var i logicalIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if json.Unmarshal(raw, &i) != nil || json.Unmarshal(cred, &c) != nil || keys[c.NodeID] == nil || i.Workspace != testWorkspace || i.ActorNode != c.NodeID || tokens[c.NodeID] != c.Token || c.Sequence != seq[c.NodeID]+1 || r.URL.Path != "/v1/database-join/"+strings.TrimPrefix(i.Action, "join_challenge_") {
			t.Error("wrong challenge request")
			w.WriteHeader(403)
			return
		}
		canonical, _ := json.Marshal(i)
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, c.Token, c.Sequence, raw)
		sum := sha256.Sum256(input)
		sig, _ := base64.RawURLEncoding.DecodeString(c.Proof)
		if !bytes.Equal(raw, canonical) || len(sig) != 64 || !ecdsa.Verify(&keys[c.NodeID].PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("unbound challenge proof")
			w.WriteHeader(403)
			return
		}
		seq[c.NodeID] = c.Sequence
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch i.Action {
		case "join_challenge_source":
			if i.ActorNode != "kilo" || i.Reference != "next" {
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"challenge": challenge})
		case "join_challenge_offer":
			var o JoinChallengeOffer
			if i.ActorNode != "kilo" || i.Reference != joinDigest(body) || json.Unmarshal(body, &o) != nil || o.Scope != scope {
				w.WriteHeader(403)
				return
			}
			stored = &o
			json.NewEncoder(w).Encode(map[string]bool{"accepted": true})
		case "join_challenge_recipient":
			if i.ActorNode != "termux" || stored == nil || i.Reference != "next" {
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"challenge": JoinRecipientChallenge{scope, decision, stored.Ciphertext}})
		case "join_challenge_answer":
			var a JoinChallengeAnswer
			if i.ActorNode != "termux" || stored == nil || i.Reference != joinDigest(body) || json.Unmarshal(body, &a) != nil || a.Scope != scope {
				w.WriteHeader(403)
				return
			}
			v, e := base64.RawURLEncoding.DecodeString(a.Response)
			if e != nil || joinDigest(v) != stored.ResponseSHA256 {
				w.WriteHeader(403)
				return
			}
			verified = true
			json.NewEncoder(w).Encode(map[string]bool{"accepted": true})
		default:
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	session := func(node string) *Session {
		client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, keys[node])
		if err != nil {
			t.Fatal(err)
		}
		return &Session{client: client, nodeID: node, token: tokens[node], fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	}
	k, u := session("kilo"), session("termux")
	job, err := k.PollJoinSourceChallenge(t.Context())
	if err != nil || job == nil {
		t.Fatal(err)
	}
	o, err := CreateJoinChallengeOffer(t.Context(), *job, &authority.PublicKey, now, policy)
	if err != nil {
		t.Fatal(err)
	}
	if err = k.SubmitJoinChallengeOffer(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if verified {
		t.Fatal("offer falsely verified possession")
	}
	dest, err := u.PollJoinRecipientChallenge(t.Context())
	if err != nil || dest == nil {
		t.Fatal(err)
	}
	a, err := AnswerJoinChallenge(t.Context(), *dest, &authority.PublicKey, now, recovery, policy)
	if err != nil {
		t.Fatal(err)
	}
	if err = u.SubmitJoinChallengeAnswer(t.Context(), a); err != nil || !verified || seq["kilo"] != 2 || seq["termux"] != 2 {
		t.Fatal("possession proof failed", err)
	}
}
