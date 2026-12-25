package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/hpke"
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

func TestR2JoinSignedPermitBindsExactRecipientAndHistoricalManifest(t *testing.T) {
	now := time.Now()
	pin := newKey(t)
	target, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		t.Fatal(e)
	}
	source, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		t.Fatal(e)
	}
	d := JoinDecision{Workspace: testWorkspace, GraphID: strings.Repeat("a", 64), TicketHash: tokenOfByte(8), SourceNode: "kilo", Dataset: "database", Strategy: "logical-merge", ManifestDigest: strings.Repeat("b", 64), ReceiptDigest: strings.Repeat("c", 64), Generation: 1, KeyEpoch: 1, ExpiresAt: now.Add(-time.Hour).UnixMilli()}
	i := JoinRestoreIntent{Kind: "r2-existing-baseline", Workspace: d.Workspace, GraphID: d.GraphID, TicketHash: d.TicketHash, SourceNode: d.SourceNode, RecipientNode: "light", SourceRecoveryFingerprint: joinDigest(source.PublicKey().Bytes()), RecipientFingerprint: tokenOfByte(5), RecipientRecoveryFingerprint: joinDigest(target.PublicKey().Bytes()), Dataset: d.Dataset, ManifestDigest: d.ManifestDigest, ReceiptDigest: d.ReceiptDigest, Generation: d.Generation, KeyEpoch: d.KeyEpoch, PolicyEpoch: 1, ExpiresAt: now.Add(time.Hour).UnixMilli()}
	raw, e := json.Marshal([]any{"wick-join-r2-restore-v1", i.Workspace, i.GraphID, i.TicketHash, i.SourceNode, i.RecipientNode, i.SourceRecoveryFingerprint, i.RecipientFingerprint, i.RecipientRecoveryFingerprint, i.Dataset, i.ManifestDigest, i.ReceiptDigest, i.Generation, i.KeyEpoch, i.PolicyEpoch, i.ExpiresAt})
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(raw)
	r, s, e := ecdsa.Sign(rand.Reader, pin, sum[:])
	if e != nil {
		t.Fatal(e)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	p := SignedJoinRestorePermit{Intent: i, Signature: base64.RawURLEncoding.EncodeToString(sig), RecipientPublic: base64.RawURLEncoding.EncodeToString(target.PublicKey().Bytes()), EnvelopeDigest: strings.Repeat("d", 64)}
	for _, local := range []struct{ n, fp string }{{"kilo", i.SourceRecoveryFingerprint}, {"light", i.RecipientRecoveryFingerprint}} {
		v, e := VerifyJoinRestorePermit(p, &pin.PublicKey, d, local.n, local.fp, now)
		if e != nil || v.Intent() != i {
			t.Fatal("exact restore approval rejected", e)
		}
	}
	// Workspace custodian is an exact additional owner-signed scope, not a
	// local device identity and not an inferred fallback.
	ws := p
	ws.Intent.WorkspaceRecoveryFingerprint = strings.Repeat("f", 64)
	ws.Intent.WorkspaceRecoveryEnvelopeSHA256 = strings.Repeat("7", 64)
	ws.Intent.WorkspaceRecoveryKeyID = "snapshot-key"
	if _, e = VerifyJoinRestorePermit(ws, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now); e == nil {
		t.Fatal("unsigned workspace scope accepted")
	}
	claims := []any{"wick-join-r2-restore-v1", i.Workspace, i.GraphID, i.TicketHash, i.SourceNode, i.RecipientNode, i.SourceRecoveryFingerprint, i.RecipientFingerprint, i.RecipientRecoveryFingerprint, i.Dataset, i.ManifestDigest, i.ReceiptDigest, i.Generation, i.KeyEpoch, i.PolicyEpoch, i.ExpiresAt, "workspace-recovery", ws.Intent.WorkspaceRecoveryFingerprint, ws.Intent.WorkspaceRecoveryEnvelopeSHA256, ws.Intent.WorkspaceRecoveryKeyID}
	wsRaw, e := json.Marshal(claims)
	if e != nil {
		t.Fatal(e)
	}
	wsDigest := sha256.Sum256(wsRaw)
	wr, ww, e := ecdsa.Sign(rand.Reader, pin, wsDigest[:])
	if e != nil {
		t.Fatal(e)
	}
	wr.FillBytes(sig[:32])
	ww.FillBytes(sig[32:])
	ws.Signature = base64.RawURLEncoding.EncodeToString(sig)
	if _, e = VerifyJoinRestorePermit(ws, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now); e != nil {
		t.Fatal("exact workspace permit denied", e)
	}
	ws.Intent.WorkspaceRecoveryEnvelopeSHA256 = strings.Repeat("8", 64)
	if _, e = VerifyJoinRestorePermit(ws, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now); e == nil {
		t.Fatal("workspace envelope substitution accepted")
	}
	bad := p
	bad.Intent.ReceiptDigest = strings.Repeat("e", 64)
	if _, e = VerifyJoinRestorePermit(bad, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now); e == nil {
		t.Fatal("changed receipt accepted")
	}
	if _, e = VerifyJoinRestorePermit(p, &pin.PublicKey, d, "other", i.RecipientRecoveryFingerprint, now); e == nil {
		t.Fatal("foreign node accepted")
	}
	if _, e = VerifyJoinRestorePermit(p, &pin.PublicKey, d, "light", i.SourceRecoveryFingerprint, now); e == nil {
		t.Fatal("wrong recovery identity accepted")
	}
	if _, e = VerifyJoinRestorePermit(p, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now.Add(2*time.Hour)); e == nil {
		t.Fatal("expired restore permit accepted")
	}
	bad = p
	bad.RecipientPublic = base64.RawURLEncoding.EncodeToString(source.PublicKey().Bytes())
	if _, e = VerifyJoinRestorePermit(bad, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now); e == nil {
		t.Fatal("wrong public key accepted")
	}
	p.EnvelopeCommitted = true
	p.SchemaDigest = strings.Repeat("9", 64)
	body, e := json.Marshal([]any{"wick-join-r2-artifact-v1", i.Workspace, i.GraphID, i.TicketHash, i.ManifestDigest, i.ReceiptDigest, i.RecipientNode, i.RecipientRecoveryFingerprint, p.EnvelopeDigest, p.SchemaDigest})
	if e != nil {
		t.Fatal(e)
	}
	h := sha256.Sum256(body)
	ar, as, e := ecdsa.Sign(rand.Reader, pin, h[:])
	if e != nil {
		t.Fatal(e)
	}
	aSig := make([]byte, 64)
	ar.FillBytes(aSig[:32])
	as.FillBytes(aSig[32:])
	p.ArtifactSignature = base64.RawURLEncoding.EncodeToString(aSig)
	v, e := VerifyJoinRestorePermit(p, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now)
	if e != nil || !v.EnvelopeReady() {
		t.Fatal("signed exact schema artifact not accepted", e)
	}
	// The exact signed preview can be retained even if the source was offline
	// when it completed. Expiration must not create a new live storage permit.
	p.Preview = &JoinRestorePreview{ManifestDigest: i.ManifestDigest, ReceiptDigest: i.ReceiptDigest, SchemaDigest: p.SchemaDigest, ConnectorCount: 24, CustomDefinitionCount: 1, VerifiedAt: now.UnixMilli()}
	previewBody, err := json.Marshal([]any{"wick-join-r2-preview-v1", i.Workspace, i.GraphID, i.TicketHash, i.SourceNode, i.RecipientNode, i.ManifestDigest, i.ReceiptDigest, p.Preview.SchemaDigest, p.Preview.ConnectorCount, p.Preview.CustomDefinitionCount, p.Preview.VerifiedAt})
	if err != nil {
		t.Fatal(err)
	}
	previewHash := sha256.Sum256(previewBody)
	pr, ps, err := ecdsa.Sign(rand.Reader, pin, previewHash[:])
	if err != nil {
		t.Fatal(err)
	}
	previewSig := make([]byte, 64)
	pr.FillBytes(previewSig[:32])
	ps.FillBytes(previewSig[32:])
	p.PreviewSignature = base64.RawURLEncoding.EncodeToString(previewSig)
	later := now.Add(2 * time.Hour)
	if err = VerifyHistoricalJoinRestorePreview(p, &pin.PublicKey, d, "kilo", i.SourceRecoveryFingerprint, later); err != nil {
		t.Fatal("historical source ack denied", err)
	}
	if err = VerifyHistoricalJoinRestorePreview(p, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, later); err != nil {
		t.Fatal("historical recipient ack denied", err)
	}
	if _, err = VerifyJoinRestorePermit(p, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, later); err == nil {
		t.Fatal("expired live permit accepted")
	}
	if err = VerifyHistoricalJoinRestorePreview(p, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now.Add(-time.Second)); err == nil {
		t.Fatal("future preview accepted")
	}
	p.Preview.ConnectorCount++
	if err = VerifyHistoricalJoinRestorePreview(p, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, later); err == nil {
		t.Fatal("tampered preview accepted")
	}
	p.Preview.ConnectorCount--
	p.SchemaDigest = strings.Repeat("8", 64)
	if _, e = VerifyJoinRestorePermit(p, &pin.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now); e == nil {
		t.Fatal("tampered schema commitment accepted")
	}

}

func TestJoinR2PrivateTransportUsesExactEnrolledProofAndOriginalCiphertext(t *testing.T) {
	now := time.Now()
	signer := newKey(t)
	sourceKey, targetKey := newKey(t), newKey(t)
	sourceFP, _ := Fingerprint(&sourceKey.PublicKey)
	targetFP, _ := Fingerprint(&targetKey.PublicKey)
	sourceRecovery, _ := hpke.MLKEM768X25519().GenerateKey()
	targetRecovery, _ := hpke.MLKEM768X25519().GenerateKey()
	body := bytes.Repeat([]byte{7}, 4096)
	m := snapshotstream.ChunkManifest{Format: snapshotstream.Format, Workspace: testWorkspace, Sender: "kilo", Receiver: "kilo", Dataset: "all", SnapshotID: "snap", KeyID: "key", KeyEpoch: 1, Generation: 1, PlainBytes: 4095, CipherBytes: int64(len(body)), CipherSHA256: joinDigest(body), ChunkSHA256s: []string{joinDigest(body)}, GraphID: strings.Repeat("a", 64), PolicyEpoch: 1}
	rawManifest, _ := json.Marshal(m)
	receipt := snapshotstream.ChunkReceipt{Claims: []json.RawMessage{json.RawMessage(`"fixture"`)}, Signature: []byte("test-only")}
	rawReceipt, _ := json.Marshal(receipt)
	d := JoinDecision{Workspace: testWorkspace, SourceNode: "kilo", Dataset: "all", Strategy: "logical-merge", GraphID: m.GraphID, TicketHash: tokenOfByte(3), ManifestDigest: joinDigest(rawManifest), ReceiptDigest: joinDigest(rawReceipt), Generation: 1, KeyEpoch: 1, ExpiresAt: now.Add(-time.Minute).UnixMilli()}
	i := JoinRestoreIntent{Kind: "r2-existing-baseline", Workspace: d.Workspace, GraphID: d.GraphID, TicketHash: d.TicketHash, SourceNode: d.SourceNode, RecipientNode: "light", SourceRecoveryFingerprint: joinDigest(sourceRecovery.PublicKey().Bytes()), RecipientFingerprint: targetFP, RecipientRecoveryFingerprint: joinDigest(targetRecovery.PublicKey().Bytes()), Dataset: d.Dataset, ManifestDigest: d.ManifestDigest, ReceiptDigest: d.ReceiptDigest, Generation: 1, KeyEpoch: 1, PolicyEpoch: 1, ExpiresAt: now.Add(time.Hour).UnixMilli()}
	sign := func(v any) string {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		h := sha256.Sum256(b)
		r, s, e := ecdsa.Sign(rand.Reader, signer, h[:])
		if e != nil {
			t.Fatal(e)
		}
		raw := make([]byte, 64)
		r.FillBytes(raw[:32])
		s.FillBytes(raw[32:])
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	permit := SignedJoinRestorePermit{Intent: i, RecipientPublic: base64.RawURLEncoding.EncodeToString(targetRecovery.PublicKey().Bytes()), Signature: sign([]any{"wick-join-r2-restore-v1", i.Workspace, i.GraphID, i.TicketHash, i.SourceNode, i.RecipientNode, i.SourceRecoveryFingerprint, i.RecipientFingerprint, i.RecipientRecoveryFingerprint, i.Dataset, i.ManifestDigest, i.ReceiptDigest, i.Generation, i.KeyEpoch, i.PolicyEpoch, i.ExpiresAt})}
	tokens := map[string]string{"kilo": tokenOfByte(4), "light": tokenOfByte(5)}
	keys := map[string]*ecdsa.PrivateKey{"kilo": sourceKey, "light": targetKey}
	seq := map[string]uint64{}
	encrypted := bytes.Repeat([]byte{8}, 1500)
	published := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Join-Intent"))
		credRaw, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Join-Credential"))
		var q joinR2Intent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if json.Unmarshal(raw, &q) != nil || json.Unmarshal(credRaw, &c) != nil || keys[c.NodeID] == nil || q.Actor != c.NodeID || q.Workspace != testWorkspace || tokens[c.NodeID] != c.Token || c.Sequence != seq[c.NodeID]+1 || r.URL.Path != "/v1/database-join/r2/"+strings.TrimPrefix(q.Action, "join_r2_") {
			w.WriteHeader(403)
			return
		}
		input := deviceProofInput(q.Workspace, q.Actor, syncProofPath, c.Token, c.Sequence, raw)
		h := sha256.Sum256(input)
		sig, _ := base64.RawURLEncoding.DecodeString(c.Proof)
		canonical, _ := json.Marshal(q)
		if len(sig) != 64 || !bytes.Equal(raw, canonical) || !ecdsa.Verify(&keys[c.NodeID].PublicKey, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("invalid exact proof")
			w.WriteHeader(403)
			return
		}
		seq[c.NodeID] = c.Sequence
		w.Header().Set("Content-Type", "application/json")
		if q.Action != "join_r2_poll" && (q.TicketHash != i.TicketHash || q.ManifestDigest != i.ManifestDigest || q.RecipientNode != i.RecipientNode) {
			w.WriteHeader(403)
			return
		}
		switch q.Action {
		case "join_r2_poll":
			if q.TicketHash != "" && q.TicketHash != i.TicketHash {
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"permit": permit})
		case "join_r2_publish_envelope":
			got, _ := io.ReadAll(r.Body)
			if q.Actor != "kilo" || r.Method != "PUT" || !bytes.Equal(got, encrypted) || q.EnvelopeDigest != joinDigest(encrypted) || !joinHash.MatchString(q.SchemaDigest) {
				w.WriteHeader(403)
				return
			}
			permit.EnvelopeDigest = q.EnvelopeDigest
			permit.SchemaDigest = q.SchemaDigest
			permit.EnvelopeCommitted = true
			permit.ArtifactSignature = sign([]any{"wick-join-r2-artifact-v1", i.Workspace, i.GraphID, i.TicketHash, i.ManifestDigest, i.ReceiptDigest, i.RecipientNode, i.RecipientRecoveryFingerprint, permit.EnvelopeDigest, permit.SchemaDigest})
			published = true
			json.NewEncoder(w).Encode(map[string]any{"digest": q.EnvelopeDigest, "stored": true, "created": true})
		case "join_r2_read_envelope":
			if !published || q.Actor != "light" || q.EnvelopeDigest != permit.EnvelopeDigest {
				w.WriteHeader(403)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(encrypted)
		case "join_r2_read_manifest":
			if !published || q.Actor != "light" {
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(JoinR2Manifest{Manifest: m, Receipt: receipt, EnvelopeDigest: permit.EnvelopeDigest})
		case "join_r2_read_chunk":
			if !published || q.Actor != "light" || q.Index == nil || *q.Index != 0 || q.ChunkDigest != joinDigest(body) {
				w.WriteHeader(403)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(body)
		default:
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	session := func(node string, fp string) *Session {
		c, e := NewWithDeviceProof(server.URL, testWorkspace, roots, keys[node])
		if e != nil {
			t.Fatal(e)
		}
		return &Session{client: c, nodeID: node, token: tokens[node], fingerprint: fp, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	}
	a, b := session("kilo", sourceFP), session("light", targetFP)
	pol, e := a.PollJoinR2RestoreForTicket(t.Context(), i.TicketHash)
	if e != nil || pol == nil {
		t.Fatal(e)
	}
	v, e := VerifyJoinRestorePermit(*pol, &signer.PublicKey, d, "kilo", i.SourceRecoveryFingerprint, now)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.PublishJoinR2Envelope(t.Context(), v, encrypted, strings.Repeat("9", 64)); e != nil {
		t.Fatal(e)
	}
	pol, e = b.PollJoinR2RestoreForTicket(t.Context(), i.TicketHash)
	if e != nil || pol == nil {
		t.Fatal(e)
	}
	v, e = VerifyJoinRestorePermit(*pol, &signer.PublicKey, d, "light", i.RecipientRecoveryFingerprint, now)
	if e != nil {
		t.Fatal(e)
	}
	got, e := b.ReadJoinR2Envelope(t.Context(), v)
	if e != nil || !bytes.Equal(got, encrypted) {
		t.Fatal("opaque envelope mismatch", e)
	}
	manifest, e := b.ReadJoinR2Manifest(t.Context(), v)
	if e != nil || manifest.Manifest.Receiver != "kilo" {
		t.Fatal("original immutable manifest changed", e)
	}
	chunk, e := b.ReadJoinR2Chunk(t.Context(), v, snapshotstream.ImmutableChunkRequest{Index: 0, Bytes: int64(len(body)), SHA256: joinDigest(body), ManifestSHA256: i.ManifestDigest})
	if e != nil || !bytes.Equal(chunk, body) {
		t.Fatal("exact recipient read failed", e)
	}
	if _, e = a.ReadJoinR2Chunk(t.Context(), v, snapshotstream.ImmutableChunkRequest{Index: 0, Bytes: int64(len(body)), SHA256: joinDigest(body), ManifestSHA256: i.ManifestDigest}); e == nil {
		t.Fatal("source used recipient read permit")
	}
}
