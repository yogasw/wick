package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestRebaselineValidationBulkTokenRangeAndLocalDigest(t *testing.T) {
	now := time.Now()
	pin, validator := newKey(t), newKey(t)
	fp, _ := Fingerprint(&validator.PublicKey)
	h := func(s string) string { return strings.Repeat(s, 64) }
	op, workspace, graph := h("a"), testWorkspace, h("b")
	chunks := [][]byte{bytes.Repeat([]byte{1}, 4096), bytes.Repeat([]byte{2}, 4096), bytes.Repeat([]byte{3}, 4096)}
	digests := []string{joinDigest(chunks[0]), joinDigest(chunks[1]), joinDigest(chunks[2])}
	manifestSHA := h("f")
	body := RebaselineValidationBody{Version: 1, Audience: rebaselineValidationAudience, OperationID: op, ProposalSHA256: h("c"), Workspace: workspace, SourceNode: "source",
		Validator: RebaselineValidator{NodeID: "validator", ProofFingerprint: fp, RecoveryFingerprint: h("d"), Mode: "detached-r2-restore-v1"}, GraphID: graph, ManifestSHA256: manifestSHA, ReceiptSHA256: h("e"),
		SnapshotID: "rb-" + op, KeyID: "rb-data-" + op, KeyEpoch: 3, PolicyEpoch: 3, Generation: 1, SchemaSHA256: h("e"), RecipientEnvelopeSHA256: h("9"), ExpiresAt: now.Add(10 * time.Minute).Unix()}
	bodyJSON, _ := json.Marshal(body)
	sum := sha256.Sum256(append([]byte(rebaselineValidationDomain), bodyJSON...))
	rr, ss, e := ecdsa.Sign(rand.Reader, pin, sum[:])
	if e != nil {
		t.Fatal(e)
	}
	sig := make([]byte, 64)
	rr.FillBytes(sig[:32])
	ss.FillBytes(sig[32:])
	permit, e := VerifyRebaselineValidationPermit(SignedRebaselineValidationPermit{Body: body, Signature: base64.RawURLEncoding.EncodeToString(sig)}, &pin.PublicKey, workspace, graph, "validator", fp, body.Validator.RecoveryFingerprint, now)
	if e != nil {
		t.Fatal(e)
	}
	bulkToken := strings.Repeat("Q", 43)
	var opens, reads atomic.Int32
	openMax, corrupt, refuse := 8, false, ""
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case rebaselineValidationPath + "open_bulk":
			raw, _ := base64.RawURLEncoding.Strict().DecodeString(req.Header.Get(rebaselineValidationIntentHeader))
			var i rebaselineValidationIntent
			if json.Unmarshal(raw, &i) != nil || i.Action != "rebaseline_validation_open_bulk" || i.PermitSHA256 != permit.Digest() || i.ManifestSHA256 != manifestSHA || req.Header.Get(rebaselineValidationCredentialHeader) == "" {
				t.Error("open_bulk must carry the permit-scoped device proof")
			}
			opens.Add(1)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(RebaselineValidationBulk{Token: bulkToken, ExpiresAt: now.Add(5 * time.Minute).Unix(), MaxChunks: openMax})
		case rebaselineValidationPath + "read_chunks":
			reads.Add(1)
			raw, _ := base64.RawURLEncoding.Strict().DecodeString(req.Header.Get("Wick-Rebaseline-Validation-Bulk"))
			want := `{"operationId":"` + op + `","token":"` + bulkToken + `","start":0,"count":3}`
			if string(raw) != want || req.Header.Get(rebaselineValidationCredentialHeader) != "" {
				t.Errorf("bulk header not canonical or carried a device credential: %s", raw)
			}
			if refuse != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(map[string]string{"error": refuse})
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			for j, c := range chunks {
				if corrupt && j == 1 {
					c = bytes.Clone(c)
					c[9] ^= 1
				}
				w.Write(c)
			}
		default:
			t.Errorf("unexpected path %s", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	c, e := NewWithDeviceProof(server.URL, workspace, roots, validator)
	if e != nil {
		t.Fatal(e)
	}
	s := &Session{client: c, nodeID: "validator", token: tokenOfByte(9), fingerprint: fp, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	ctx := t.Context()
	reqs := make([]snapshotstream.ImmutableChunkRequest, 3)
	for j := range reqs {
		reqs[j] = snapshotstream.ImmutableChunkRequest{Index: j, Bytes: 4096, SHA256: digests[j], ManifestSHA256: manifestSHA}
	}

	bulk, e := s.OpenRebaselineValidationBulk(ctx, permit)
	if e != nil || bulk.Token != bulkToken {
		t.Fatal("open_bulk failed", e)
	}
	parts, e := s.ReadRebaselineValidationChunks(ctx, permit, bulk, reqs)
	if e != nil || len(parts) != 3 || !bytes.Equal(parts[0], chunks[0]) || !bytes.Equal(parts[2], chunks[2]) {
		t.Fatal("bulk range read failed", e)
	}

	// A flipped byte in one chunk is rejected locally and names the index.
	corrupt = true
	if _, e = s.ReadRebaselineValidationChunks(ctx, permit, bulk, reqs); e == nil || !strings.Contains(e.Error(), "read_chunks_digest_mismatch index=1") {
		t.Fatal("corrupt bulk chunk accepted", e)
	}
	corrupt = false

	// Named server refusals pass through for the fallback decision.
	refuse = "rebaseline_denied:signer_bulk_token_expired"
	var refused *RebaselineValidationRefused
	if _, e = s.ReadRebaselineValidationChunks(ctx, permit, bulk, reqs); !errors.As(e, &refused) || refused.Reason != refuse {
		t.Fatal("bulk refusal reason lost", e)
	}
	refuse = ""

	// Shape checks never reach the server: foreign manifest, gaps, oversize,
	// and a token the client already knows is expired.
	before := reads.Load()
	foreign := append([]snapshotstream.ImmutableChunkRequest(nil), reqs...)
	foreign[1].ManifestSHA256 = h("7")
	gap := []snapshotstream.ImmutableChunkRequest{reqs[0], reqs[2]}
	if _, e = s.ReadRebaselineValidationChunks(ctx, permit, bulk, foreign); e == nil {
		t.Fatal("foreign manifest chunk requested")
	}
	if _, e = s.ReadRebaselineValidationChunks(ctx, permit, bulk, gap); e == nil {
		t.Fatal("non-contiguous range requested")
	}
	if _, e = s.ReadRebaselineValidationChunks(ctx, permit, &RebaselineValidationBulk{Token: bulkToken, ExpiresAt: bulk.ExpiresAt, MaxChunks: 2}, reqs); e == nil {
		t.Fatal("range above the token cap requested")
	}
	expired := *bulk
	expired.ExpiresAt = now.Add(-time.Second).Unix()
	if _, e = s.ReadRebaselineValidationChunks(ctx, permit, &expired, reqs); !errors.As(e, &refused) || !strings.Contains(refused.Reason, "bulk_token_expired") {
		t.Fatal("expired token used", e)
	}
	if reads.Load() != before {
		t.Fatal("invalid bulk request reached the server")
	}

	// A token cap outside 1..8 is refused at open.
	openMax = 64
	if _, e = s.OpenRebaselineValidationBulk(ctx, permit); e == nil || !strings.Contains(e.Error(), "open_bulk_response_shape") {
		t.Fatal("oversized token cap accepted", e)
	}
	if opens.Load() != 2 {
		t.Fatalf("open_bulk calls = %d", opens.Load())
	}
}
