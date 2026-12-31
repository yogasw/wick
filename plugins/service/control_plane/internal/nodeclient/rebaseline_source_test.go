package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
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

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

func TestRebaselineSourceExactEnrolledProofRoute(t *testing.T) {
	device := newKey(t)
	token := tokenOfByte(9)
	op, digest := strings.Repeat("a", 64), strings.Repeat("b", 64)
	seq := uint64(0)
	mode := "ok"
	prepared := []byte(`{"preparation":{}}`)
	expiredPrep := []byte(`{"operationId":"` + op + `","workspace":"` + testWorkspace + `","sourceNode":"node","priorPhysicalProvisionSHA256":"` + digest + `","expiresAt":12345}`)
	ackPrepared := append(append([]byte(`{"preparation":`), expiredPrep...), '}')
	grant := strings.Repeat("d", 64)
	opaque := bytes.Repeat([]byte{1}, 1024)
	scope := chunkwire.KeyEnvelopeIntent{Action: chunkwire.StoreKeyEnvelope, Workspace: testWorkspace, ActorNode: "node",
		Purpose: "snapshot", Dataset: "all", Sender: "node", Receiver: "node", KeyID: "rb-data-" + op, KeyEpoch: 2,
		RecoveryFingerprint: strings.Repeat("c", 64), EnvelopeSHA256: sourceDigest(opaque)}
	custody := []byte(`{"format":"synthetic"}`)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, e := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		cred, e2 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Credential"))
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if e != nil || e2 != nil || json.Unmarshal(cred, &c) != nil || c.NodeID != "node" || c.Token != token || c.Sequence != seq+1 || r.Method != "POST" || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("wrong source proof")
			w.WriteHeader(403)
			return
		}
		sum := sha256.Sum256(deviceProofInput(testWorkspace, "node", syncProofPath, c.Token, c.Sequence, raw))
		sig, e := base64.RawURLEncoding.DecodeString(c.Proof)
		if e != nil || len(sig) != 64 || !ecdsa.Verify(&device.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("wrong signed intent")
			w.WriteHeader(403)
			return
		}
		seq = c.Sequence
		body, _ := io.ReadAll(r.Body)
		var expected string
		response := any(rebaselineSourceVerified{true})
		prefix := `,"workspace":"` + testWorkspace + `","actor_node":"node"`
		ref := prefix + `,"operationId":"` + op + `","proposalSHA256":"` + digest + `"`
		switch r.URL.Path {
		case rebaselineSourceOrigin + "propose":
			expected = `{"action":"propose_rebaseline_candidate"` + prefix + `,"candidateSHA256":"` + sourceDigest(append([]byte("wick/control-plane-rebaseline-candidate/v1\x00"), prepared...)) + `"}`
			if !bytes.Equal(body, prepared) {
				t.Error("candidate body")
			}
			response = RebaselineSourceProposalResult{digest, "awaiting-owner"}
		case rebaselineSourceOrigin + "recover_expired":
			sum := RebaselinePreparationSHA256(expiredPrep)
			expected = `{"action":"recover_expired_rebaseline_preparation"` + prefix + `,"operationId":"` + op +
				`","preparationSHA256":"` + sum + `","priorPhysicalProvisionSHA256":"` + digest + `","expiresAt":12345}`
			if !bytes.Equal(body, expiredPrep) {
				t.Error("expired preparation body")
			}
			response = RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: op, PreparationSHA256: sum}
		case rebaselineSourceOrigin + "ack":
			expected = `{"action":"read_rebaseline_candidate_ack"` + prefix + `,"operationId":"` + op + `","preparationSHA256":"` + RebaselinePreparationSHA256(expiredPrep) + `","priorPhysicalProvisionSHA256":"` + digest + `","candidateSHA256":"` + sourceDigest(append([]byte("wick/control-plane-rebaseline-candidate/v1\x00"), ackPrepared...)) + `"}`
			if len(body) != 0 {
				t.Error("ack body must be empty")
			}
			response = RebaselineCandidateAck{Status: "recorded-expired", ProposalSHA256: digest}
		case rebaselineSourceOrigin + "recover_continuation":
			sum := RebaselinePreparationSHA256(expiredPrep)
			expected = `{"action":"recover_rebaseline_continuation"` + prefix + `,"operationId":"` + op + `","preparationSHA256":"` + sum + `","priorPhysicalProvisionSHA256":"` + digest + `","expiresAt":12345,"continuationGrantSHA256":"` + grant + `"}`
			if !bytes.Equal(body, expiredPrep) {
				t.Error("continuation body")
			}
			response = RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: op, PreparationSHA256: sum, ProposalSHA256: digest, ContinuationGrantSHA256: grant, ContinuationGrantExpiresAt: 12346}
		case rebaselineSourceOrigin + "approval":
			expected = `{"action":"read_rebaseline_approval"` + ref + `}`
			response = struct {
				Approval json.RawMessage `json:"approval"`
			}{json.RawMessage(`{"proposal":{}}`)}
		case rebaselineSourceOrigin + "setup":
			expected = `{"action":"read_rebaseline_setup"` + ref + `}`
			response = RebaselineSourceSetup{json.RawMessage(`{"proposal":{}}`), RebaselineSourcePackage{"{}", "{}", []byte{1}}}
		case rebaselineSourceOrigin + "activation":
			expected = `{"action":"read_rebaseline_activation"` + ref + `}`
			response = RebaselineSourceActivation{json.RawMessage(`{"proposal":{}}`), json.RawMessage(`{"body":{}}`), "{}", true}
		case rebaselineSourceOrigin + "verify_setup":
			expected = `{"action":"verify_rebaseline_setup"` + ref + `}`
		case rebaselineSourceOrigin + "custody":
			expected = `{"action":"record_rebaseline_custody"` + ref + `,"custodySHA256":"` + sourceDigest(custody) + `"}`
			if !bytes.Equal(body, custody) {
				t.Error("custody body")
			}
		case rebaselineSourceOrigin + "envelope":
			expected = `{"action":"store_rebaseline_key_envelope"` + ref + `,"purpose":"snapshot","dataset":"all","sender":"node","receiver":"node","keyId":"` + scope.KeyID + `","keyEpoch":2,"recoveryFingerprint":"` + scope.RecoveryFingerprint + `","envelopeSHA256":"` + scope.EnvelopeSHA256 + `"}`
			if !bytes.Equal(body, opaque) {
				t.Error("envelope body")
			}
		default:
			t.Error("unexpected route")
			w.WriteHeader(403)
			return
		}
		if string(raw) != expected {
			t.Errorf("wrong canonical intent for %s", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		if mode == "denied" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if mode == "wrong" {
			w.Write([]byte(`{"verified":true,"extra":true}`))
			return
		}
		result, _ := json.Marshal(response)
		w.Write(result)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, e := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if e != nil {
		t.Fatal(e)
	}
	session := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	if _, e = session.ProposeRebaselineSource(t.Context(), prepared); e != nil {
		t.Fatal(e)
	}
	if _, e = session.ReadRebaselineSourceApproval(t.Context(), op, digest); e != nil {
		t.Fatal(e)
	}
	if _, e = session.ReadRebaselineSourceSetup(t.Context(), op, digest); e != nil {
		t.Fatal(e)
	}
	if e = session.VerifyRebaselineSourceSetup(t.Context(), op, digest); e != nil {
		t.Fatal(e)
	}
	if e = session.RecordRebaselineSourceCustody(t.Context(), op, digest, custody); e != nil {
		t.Fatal(e)
	}
	if e = session.StoreRebaselineSourceEnvelope(t.Context(), op, digest, scope, opaque); e != nil {
		t.Fatal(e)
	}
	if _, e = session.ReadRebaselineSourceActivation(t.Context(), op, digest); e != nil {
		t.Fatal(e)
	}
	if recovered, e := session.RecoverExpiredRebaselineSource(t.Context(), expiredPrep); e != nil || recovered.Status != "expired-unsigned-abandoned" {
		t.Fatal("exact recovery endpoint failed", e)
	}
	if seq != 8 {
		t.Fatal("sequence count", seq)
	}
	if e = session.StoreRebaselineSourceEnvelope(t.Context(), op, digest, scope, []byte("raw")); e == nil || seq != 8 {
		t.Fatal("bad scope advanced sequence")
	}
	if e = session.VerifyRebaselineSourceSetup(t.Context(), "bad", digest); e == nil || seq != 8 {
		t.Fatal("invalid selector advanced")
	}
	if a, e := session.ReadRebaselineCandidateAck(t.Context(), ackPrepared); e != nil || a.Status != "recorded-expired" || a.ProposalSHA256 != digest {
		t.Fatal("exact lookup failed", e)
	}
	if a, e := session.RecoverRebaselineContinuation(t.Context(), expiredPrep, grant); e != nil || a.ContinuationGrantSHA256 != grant || a.ContinuationGrantExpiresAt != 12346 {
		t.Fatal("exact continuation failed", e)
	}
	if seq != 10 {
		t.Fatal("expected independent sequence per lookup/continuation", seq)
	}
	if _, e := session.RecoverRebaselineContinuation(t.Context(), expiredPrep, "bad"); e == nil || seq != 10 {
		t.Fatal("invalid grant dispatched")
	}
	mode = "wrong"
	if _, e := session.ReadRebaselineCandidateAck(t.Context(), ackPrepared); e == nil {
		t.Fatal("noncanonical ack accepted")
	}
	if _, e := session.RecoverRebaselineContinuation(t.Context(), expiredPrep, grant); e == nil {
		t.Fatal("noncanonical continuation accepted")
	}
	if _, e = session.RecoverExpiredRebaselineSource(t.Context(), expiredPrep); e == nil {
		t.Fatal("wrong recovery response accepted")
	}
	if e = session.VerifyRebaselineSourceSetup(t.Context(), op, digest); e == nil {
		t.Fatal("wrong response accepted")
	}
	mode = "denied"
	if _, e := session.ReadRebaselineCandidateAck(t.Context(), ackPrepared); e == nil {
		t.Fatal("denied ack accepted")
	}
	if _, e := session.RecoverRebaselineContinuation(t.Context(), expiredPrep, grant); e == nil {
		t.Fatal("denied continuation accepted")
	}
	if _, e = session.RecoverExpiredRebaselineSource(t.Context(), expiredPrep); e == nil {
		t.Fatal("revoked recovery accepted")
	}
	if e = session.VerifyRebaselineSourceSetup(t.Context(), op, digest); e == nil {
		t.Fatal("revocation accepted")
	}
}
