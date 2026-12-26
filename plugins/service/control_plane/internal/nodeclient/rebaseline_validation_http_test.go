package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRebaselineValidationHTTPExactStagedProof(t *testing.T) {
	now := time.Now()
	pin, validator, source := newKey(t), newKey(t), newKey(t)
	fp, _ := Fingerprint(&validator.PublicKey)
	h := func(s string) string { return strings.Repeat(s, 64) }
	op, workspace, graph := h("a"), testWorkspace, h("b")
	chunk, envelope := bytes.Repeat([]byte{7}, 4096), bytes.Repeat([]byte{8}, 1300)
	manifest := snapshotstream.ChunkManifest{Format: snapshotstream.Format, Workspace: workspace, Sender: "source",
		Receiver: "source", Dataset: "all", SnapshotID: "rb-" + op, KeyID: "rb-data-" + op, KeyEpoch: 3, Generation: 1,
		PlainBytes: 4095, CipherBytes: 4096, CipherSHA256: joinDigest(chunk), ChunkSHA256s: []string{joinDigest(chunk)},
		GraphID: graph, PolicyEpoch: 3}
	receipt := snapshotstream.ChunkReceipt{Claims: []json.RawMessage{json.RawMessage(`"fixture"`)}, Signature: []byte("test-only")}
	m, _ := json.Marshal(manifest)
	r, _ := json.Marshal(receipt)
	body := RebaselineValidationBody{Version: 1, Audience: rebaselineValidationAudience, OperationID: op, ProposalSHA256: h("c"), Workspace: workspace, SourceNode: "source",
		Validator: RebaselineValidator{NodeID: "validator", ProofFingerprint: fp, RecoveryFingerprint: h("d"), Mode: "detached-r2-restore-v1"}, GraphID: graph, ManifestSHA256: joinDigest(m), ReceiptSHA256: joinDigest(r),
		SnapshotID: manifest.SnapshotID, KeyID: manifest.KeyID, KeyEpoch: 3, PolicyEpoch: 3, Generation: 1, SchemaSHA256: h("e"), RecipientEnvelopeSHA256: joinDigest(envelope), ExpiresAt: now.Add(time.Minute).Unix()}
	bodyJSON, _ := json.Marshal(body)
	sum := sha256.Sum256(append([]byte(rebaselineValidationDomain), bodyJSON...))
	rr, ss, e := ecdsa.Sign(rand.Reader, pin, sum[:])
	if e != nil {
		t.Fatal(e)
	}
	sig := make([]byte, 64)
	rr.FillBytes(sig[:32])
	ss.FillBytes(sig[32:])
	signed := SignedRebaselineValidationPermit{Body: body, Signature: base64.RawURLEncoding.EncodeToString(sig)}
	permit, e := VerifyRebaselineValidationPermit(signed, &pin.PublicKey, workspace, graph, "validator", fp, body.Validator.RecoveryFingerprint, now)
	if e != nil {
		t.Fatal(e)
	}
	token := tokenOfByte(9)
	var sequence uint64
	badChunk, revoke := false, false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := base64.RawURLEncoding.Strict().DecodeString(req.Header.Get(rebaselineValidationIntentHeader))
		cred, _ := base64.RawURLEncoding.Strict().DecodeString(req.Header.Get(rebaselineValidationCredentialHeader))
		var i rebaselineValidationIntent
		var c struct {
			Proof string `json:"proof"`
		}
		if json.Unmarshal(raw, &i) != nil || json.Unmarshal(cred, &c) != nil || i.Workspace != workspace || i.Actor != "validator" || i.ValidatorNode != "validator" || i.OperationID != op ||
			req.Method != "POST" || req.URL.Path != rebaselineValidationPath+strings.TrimPrefix(i.Action, "rebaseline_validation_") {
			t.Error("wrong exact intent/path")
			w.WriteHeader(403)
			return
		}
		// Verify canonical enrolled proof-v1 over the exact operation bytes.
		canonical, _ := json.Marshal(i)
		credential, _ := json.Marshal(SyncAuthorization{"validator", token, sequence + 1, c.Proof})
		input := deviceProofInput(workspace, "validator", syncProofPath, token, sequence+1, raw)
		hash := sha256.Sum256(input)
		proof, _ := base64.RawURLEncoding.Strict().DecodeString(c.Proof)
		if !bytes.Equal(raw, canonical) || !bytes.Equal(cred, credential) || len(proof) != 64 || !ecdsa.Verify(&validator.PublicKey, hash[:], new(big.Int).SetBytes(proof[:32]), new(big.Int).SetBytes(proof[32:])) {
			t.Error("bad exact validator proof")
			w.WriteHeader(403)
			return
		}
		sequence++
		if revoke {
			w.WriteHeader(403)
			return
		}
		payload, _ := io.ReadAll(req.Body)
		w.Header().Set("Content-Type", "application/json")
		if i.Action != "rebaseline_validation_poll" && (i.PermitSHA256 != permit.Digest() || i.ManifestSHA256 != body.ManifestSHA256 || i.ReceiptSHA256 != body.ReceiptSHA256) {
			t.Error("wrong signed grant scope")
			w.WriteHeader(403)
			return
		}
		switch i.Action {
		case "rebaseline_validation_poll":
			if i.PermitSHA256 != "" || len(payload) != 0 {
				t.Error("unexpected poll payload")
			}
			json.NewEncoder(w).Encode(map[string]any{"permit": signed})
		case "rebaseline_validation_read_manifest":
			if len(payload) != 0 {
				t.Error("unexpected manifest payload")
			}
			json.NewEncoder(w).Encode(JoinR2Manifest{Manifest: manifest, Receipt: receipt, EnvelopeDigest: body.RecipientEnvelopeSHA256})
		case "rebaseline_validation_read_envelope":
			if i.EnvelopeSHA256 != body.RecipientEnvelopeSHA256 || len(payload) != 0 {
				t.Error("wrong envelope")
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(envelope)
		case "rebaseline_validation_read_chunk":
			if i.Index == nil || *i.Index != 0 || i.ChunkSHA256 != joinDigest(chunk) || len(payload) != 0 {
				t.Error("wrong chunk")
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			if badChunk {
				copyChunk := bytes.Clone(chunk)
				copyChunk[0] ^= 1
				w.Write(copyChunk)
			} else {
				w.Write(chunk)
			}
		case "rebaseline_validation_report":
			if req.Header.Get("Content-Type") != "application/json" || i.ReportSHA256 != joinDigest(payload) {
				t.Error("wrong report digest")
			}
			var p SignedRebaselineDetachedValidation
			if json.Unmarshal(payload, &p) != nil || p.Body.PermitSHA256 != permit.Digest() || p.Body.ValidatorNode != "validator" || !p.Body.ScratchCleaned || p.Body.LiveInstall {
				t.Error("wrong detached result")
			}
			json.NewEncoder(w).Encode(map[string]string{"status": "accepted", "reportSHA256": i.ReportSHA256})
		default:
			t.Error("unexpected generic operation")
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	makeSession := func(node string, key *ecdsa.PrivateKey) *Session {
		c, e := NewWithDeviceProof(server.URL, workspace, roots, key)
		if e != nil {
			t.Fatal(e)
		}
		f, _ := Fingerprint(&key.PublicKey)
		return &Session{client: c, nodeID: node, token: token, fingerprint: f, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	}
	s := makeSession("validator", validator)
	other := makeSession("source", source)
	ctx := t.Context()
	if _, e = other.ReadRebaselineValidationManifest(ctx, permit); e == nil || sequence != 0 {
		t.Fatal("source reached staged read")
	}
	if _, e = s.PollRebaselineValidation(ctx, ""); e == nil || sequence != 0 {
		t.Fatal("generic idle poll accepted")
	}
	if p, e := s.PollRebaselineValidation(ctx, op); e != nil || p == nil || *p != signed {
		t.Fatal("explicit poll failed", e)
	}
	if got, e := s.ReadRebaselineValidationManifest(ctx, permit); e != nil || got.Manifest.KeyID != manifest.KeyID {
		t.Fatal("manifest failed", e)
	}
	if b, e := s.ReadRebaselineValidationEnvelope(ctx, permit); e != nil || !bytes.Equal(b, envelope) {
		t.Fatal("envelope failed", e)
	}
	k := snapshotstream.ImmutableChunkRequest{Index: 0, Bytes: int64(len(chunk)), SHA256: joinDigest(chunk), ManifestSHA256: body.ManifestSHA256}
	if b, e := s.ReadRebaselineValidationChunk(ctx, permit, k); e != nil || !bytes.Equal(b, chunk) {
		t.Fatal("chunk failed", e)
	}
	result, e := s.SignRebaselineDetachedValidation(permit, now)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.ReportRebaselineValidation(ctx, permit, result); e != nil {
		t.Fatal("report failed", e)
	}
	if e = s.ReportRebaselineValidation(ctx, permit, result); e != nil {
		t.Fatal("exact report retry failed", e)
	}
	wrong := result
	wrong.Body.LiveInstall = true
	if e = s.ReportRebaselineValidation(ctx, permit, wrong); e == nil || sequence != 6 {
		t.Fatal("tampered report sent")
	}
	badChunk = true
	if _, e = s.ReadRebaselineValidationChunk(ctx, permit, k); e == nil {
		t.Fatal("corrupt chunk accepted")
	}
	revoke = true
	if e = s.ReportRebaselineValidation(ctx, permit, result); e == nil {
		t.Fatal("revoked report accepted")
	}
}
