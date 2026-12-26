//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
)

func TestNativeExplicitBaselineBackupRestoreLoopback(t *testing.T) {
	testNativeBaselineLoopback(t, false)
}
func TestNativeStagedBaseline154ChunkLoopback(t *testing.T) {
	if os.Getenv("WICK_TEST_STAGED_154") != "1" {
		t.Skip("explicit representative-size isolated resource test")
	}
	testNativeBaselineLoopback(t, true)
}
func testNativeBaselineLoopback(t *testing.T, staged bool) {
	ctx := t.Context()
	const workspace = "fixture-workspace"
	const nodeID = "fixture-kilo"
	root := t.TempDir()
	private := func(name string) string {
		d := filepath.Join(root, name)
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	state, sourceDir, spoolDir, cipherDir, recoveryRoot := private("state"), private("source"), private("spool"), private("cipher"), private("recovery")
	credential := filepath.Join(root, "credential")
	if err := os.WriteFile(credential, bytes.Repeat([]byte{29}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	var scratch string
	var scratchQuota int64
	for _, base := range []string{"/tmp", "/dev/shm"} {
		var fs unix.Statfs_t
		if unix.Statfs(base, &fs) == nil && fs.Type == unix.TMPFS_MAGIC {
			dir, err := os.MkdirTemp(base, "wick-baseline-node-test-")
			if err == nil {
				scratch = dir
				scratchQuota = int64(fs.Blocks) * int64(fs.Bsize)
				break
			}
		}
	}
	if scratch == "" {
		t.Skip("verified tmpfs scratch unavailable")
	}
	defer os.RemoveAll(scratch)
	sourcePath := filepath.Join(sourceDir, "synthetic.sqlite")
	db, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	blobBytes := 2097152
	maxPlain, spoolQuota := int64(8<<20), int64(10<<20)
	if staged {
		blobBytes = 153 << 20
		maxPlain = 160 << 20
		spoolQuota = 180 << 20
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE fixture(id INTEGER PRIMARY KEY, data BLOB); INSERT INTO fixture VALUES(1,zeroblob(%d))", blobBytes)); err != nil {
		t.Fatal(err)
	}
	schema, err := snapshot.OfflineSchemaDigest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	keyset, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(keyset, maxPlain)
	if err != nil {
		t.Fatal(err)
	}
	ownerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	receiptKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	receiptFP, err := nodeclient.Fingerprint(&receiptKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.RawURLEncoding.EncodeToString
	ticket, bearer := encoded(bytes.Repeat([]byte{45}, 32)), encoded(bytes.Repeat([]byte{51}, 32))
	var mu sync.Mutex
	var device *ecdsa.PublicKey
	var sequence uint64
	var manifest snapshotstream.ChunkManifest
	var manifestRaw []byte
	var manifestDigest string
	var receipt *snapshotstream.ChunkReceipt
	providerReject := staged
	var fullChecks, localChecks atomic.Int32
	var lastBoundaryChecks int32
	boundaryRequests, chunkRequests := 0, 0
	immutable := map[int][]byte{}
	phases := map[int]int{}
	uploads, restored, renewed, batches := 0, 0, 0, 0
	lost := false
	lostRange := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fail := func() { t.Error("invalid exact synthetic authority operation"); w.WriteHeader(403) }
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4*snapshotstream.ChunkBytes+1))
		if err != nil || len(raw) > 4*snapshotstream.ChunkBytes {
			fail()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/enroll" {
			var req struct {
				Ticket, Platform, Fingerprint, Proof string
				PublicKey                            struct{ Crv, Kty, X, Y string }
			}
			if json.Unmarshal(raw, &req) != nil || req.Ticket != ticket || req.Platform != "linux" || r.Method != "POST" || device != nil {
				fail()
				return
			}
			x, e1 := base64.RawURLEncoding.DecodeString(req.PublicKey.X)
			y, e2 := base64.RawURLEncoding.DecodeString(req.PublicKey.Y)
			k := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
			fp, e3 := nodeclient.Fingerprint(k)
			proof, _ := json.Marshal([]string{"wick-control-plane:enroll:v1", workspace, ticket, fp, "linux"})
			if e1 != nil || e2 != nil || e3 != nil || fp != req.Fingerprint || !verifyNodeFixtureProof(k, proof, req.Proof) {
				fail()
				return
			}
			device = k
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"node": nodeclient.Node{ID: nodeID, Label: "Fixture", Platform: "linux", Fingerprint: fp, CreatedAt: 100}, "token": bearer, "workspace": workspace})
			return
		}
		rawIntent, err := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		rawCred, e2 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Credential"))
		var i chunkwire.Intent
		var cred struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if err != nil || e2 != nil || json.Unmarshal(rawIntent, &i) != nil || json.Unmarshal(rawCred, &cred) != nil || device == nil ||
			!i.Valid() || i.Workspace != workspace || i.ActorNode != nodeID || cred.NodeID != nodeID || cred.Token != bearer || cred.Sequence != sequence+1 ||
			r.URL.Path != "/private/chunks/"+i.Action || ((i.Action == "stage" || i.Action == "ensure" || i.Action == "ensure_range") && r.Method != "PUT") || ((i.Action != "stage" && i.Action != "ensure" && i.Action != "ensure_range") && r.Method != "POST") {
			fail()
			return
		}
		bodyHash, tokenHash := sha256.Sum256(rawIntent), sha256.Sum256([]byte(bearer))
		proof, _ := json.Marshal([]string{"wick-control-plane:node-request:v1", workspace, nodeID, "POST", "/__wick-private/enrolled-sync/proof", strconv.FormatUint(cred.Sequence, 10), encoded(tokenHash[:]), encoded(bodyHash[:])})
		if !verifyNodeFixtureProof(device, proof, cred.Proof) {
			fail()
			return
		}
		sequence = cred.Sequence
		if i.Action == "receipt" || i.Action == "begin" || i.Action == "renew_receipt" {
			if staged {
				boundaryRequests++
				lastBoundaryChecks = fullChecks.Load()
			}
			h := sha256.Sum256(raw)
			if hex.EncodeToString(h[:]) != i.ManifestSHA256 {
				fail()
				return
			}
			if i.Action == "receipt" {
				if receipt == nil {
					w.Header().Set("Wick-Chunk-Status", "absent")
					w.WriteHeader(404)
					return
				}
				if i.ManifestSHA256 != manifestDigest || !bytes.Equal(raw, manifestRaw) {
					fail()
					return
				}
				_ = json.NewEncoder(w).Encode(receipt)
				return
			}
			if i.Action == "renew_receipt" {
				if receipt == nil || i.ManifestSHA256 != manifestDigest || !bytes.Equal(raw, manifestRaw) {
					fail()
					return
				}
				renewed++
				_ = json.NewEncoder(w).Encode(receipt)
				return
			}
			if (manifestDigest != "" && (manifestDigest != i.ManifestSHA256 || !bytes.Equal(raw, manifestRaw))) || json.Unmarshal(raw, &manifest) != nil || manifest.Workspace != workspace || manifest.Sender != nodeID || manifest.Receiver != nodeID || manifest.Dataset != "all" {
				fail()
				return
			}
			manifestRaw = bytes.Clone(raw)
			manifestDigest = i.ManifestSHA256
			var progress strings.Builder
			for idx := range manifest.ChunkSHA256s {
				progress.WriteByte(byte('0' + phases[idx]))
			}
			w.Header().Set("Wick-Chunk-Ensure", "v2")
			w.Header().Set("Wick-Chunk-Progress", progress.String())
			w.WriteHeader(204)
			return
		}
		if i.ManifestSHA256 != manifestDigest || manifestDigest == "" {
			fail()
			return
		}
		if i.Action == "commit" {
			if staged {
				boundaryRequests++
				lastBoundaryChecks = fullChecks.Load()
			}
			if len(immutable) != len(manifest.ChunkSHA256s) {
				fail()
				return
			}
			h := sha256.New()
			for n := range manifest.ChunkSHA256s {
				if phases[n] != 3 {
					fail()
					return
				}
				h.Write(immutable[n])
			}
			if hex.EncodeToString(h.Sum(nil)) != manifest.CipherSHA256 {
				fail()
				return
			}
			m := manifest
			now := time.Now().Unix()
			claims, _ := json.Marshal([]any{"wick-chunk-receipt-v1", manifestDigest, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, m.KeyEpoch, m.Generation, m.Generation - 1, m.PlainBytes, m.CipherBytes, m.CipherSHA256, now, now + 900})
			sum := sha256.Sum256(append([]byte("wick/snapshot-chunk-receipt/v1\x00"), claims...))
			sig, err := ecdsa.SignASN1(rand.Reader, receiptKey, sum[:])
			if err != nil {
				fail()
				return
			}
			receipt = &snapshotstream.ChunkReceipt{Signature: sig}
			if json.Unmarshal(claims, &receipt.Claims) != nil {
				fail()
				return
			}
			if !lost {
				lost = true
				panic(http.ErrAbortHandler)
			}
			_ = json.NewEncoder(w).Encode(receipt)
			return
		}
		if i.Action == "ensure_range" || i.Action == "ensure" {
			if staged {
				chunkRequests++
				if fullChecks.Load() != lastBoundaryChecks {
					t.Error("redundant full setup recheck during negotiated chunk batch")
					fail()
					return
				}
			}
			if providerReject {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if i.Index == nil || *i.Index < 0 {
				fail()
				return
			}
			start, n := *i.Index, 1
			if i.Action == "ensure_range" {
				n = i.Count
				batches++
			}
			if start+n > len(manifest.ChunkSHA256s) {
				fail()
				return
			}
			hashes := manifest.ChunkSHA256s[start : start+n]
			if n > 1 {
				h := sha256.Sum256([]byte(strings.Join(hashes, "")))
				if hex.EncodeToString(h[:]) != i.ChunkSHA256 {
					fail()
					return
				}
			} else if i.ChunkSHA256 != hashes[0] {
				fail()
				return
			}
			if len(raw) != int(min(int64(n*snapshotstream.ChunkBytes), manifest.CipherBytes-int64(start*snapshotstream.ChunkBytes))) {
				fail()
				return
			}
			for j := 0; j < n; j++ {
				body := raw[j*snapshotstream.ChunkBytes : min((j+1)*snapshotstream.ChunkBytes, len(raw))]
				h := sha256.Sum256(body)
				if hex.EncodeToString(h[:]) != hashes[j] {
					fail()
					return
				}
				if phases[start+j] < 3 {
					immutable[start+j] = bytes.Clone(body)
					phases[start+j] = 3
					uploads++
				}
				if i.Action == "ensure_range" && !lostRange {
					lostRange = true
					panic(http.ErrAbortHandler)
				}
			}
			w.WriteHeader(204)
			return
		}
		if i.Index == nil || *i.Index < 0 || *i.Index >= len(manifest.ChunkSHA256s) || i.ChunkSHA256 != manifest.ChunkSHA256s[*i.Index] {
			fail()
			return
		}
		index := *i.Index
		switch i.Action {
		case "status":
			_ = json.NewEncoder(w).Encode(map[string]int{"phase": phases[index]})
		case "stage":
			h := sha256.Sum256(raw)
			if phases[index] != 0 || hex.EncodeToString(h[:]) != i.ChunkSHA256 {
				fail()
				return
			}
			immutable[index] = bytes.Clone(raw)
			phases[index] = 1
			uploads++
			w.WriteHeader(204)
		case "promote":
			if phases[index] != 1 {
				fail()
				return
			}
			phases[index] = 2
			w.WriteHeader(204)
		case "verify":
			if phases[index] != 2 {
				fail()
				return
			}
			phases[index] = 3
			w.WriteHeader(204)
		case "read_chunk":
			if receipt == nil || phases[index] != 3 {
				fail()
				return
			}
			b := immutable[index]
			restored++
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			_, _ = w.Write(b)
		default:
			fail()
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	var out bytes.Buffer
	run := func(op string, b *nodeBaselineBindings, extra ...string) error {
		args := append([]string{op, "-state", state, "-credential", credential}, extra...)
		return runNodeWithNativeBindings(ctx, args, &out, func() ([]byte, error) { return []byte(ticket), nil }, roots, nil, b)
	}
	if err := run("prepare", nil, "-origin", server.URL, "-workspace", workspace); err != nil {
		t.Fatal(err)
	}
	if err := run("enroll", nil); err != nil {
		t.Fatal(err)
	}
	if err := run("backup-baseline", nil); !errors.Is(err, errBaselineBindings) {
		t.Fatal("default baseline command unexpectedly enabled")
	}
	now := time.Now().Unix()
	policy := nodeBaselinePolicy{Format: nodeBaselinePolicyVersion, Workspace: workspace, NodeID: nodeID, Revision: "owner-approved-fixture",
		IssuedAt: now - 1, ExpiresAt: now + 600, AllowBackup: true, AllowRestore: true,
		Capture: snapshot.FullBaselineRequest{Source: sourcePath, Scratch: scratch, SpoolPath: filepath.Join(spoolDir, "encrypted.spool"),
			Scope:      snapshotstream.Scope{Workspace: workspace, Sender: nodeID, Receiver: nodeID, SnapshotID: "fixture-baseline", Dataset: "all", KeyID: "synthetic-dataset-key"},
			Generation: 1, KeyEpoch: 1, ExpectedSchema: schema, MaxPlainBytes: maxPlain, SpoolQuotaBytes: spoolQuota, ScratchQuotaBytes: scratchQuota},
		WrappedKeyRef: "synthetic-wrapped-key", RecoveryFingerprint: strings.Repeat("a", 64), ReceiptFingerprint: receiptFP,
		TransportEndpoint: server.URL + "/private/chunks", RestoreCipherDir: cipherDir, RecoveryTarget: filepath.Join(recoveryRoot, "detached")}
	var window *snapshotstream.StagedBaselineWindow
	if staged {
		op := strings.Repeat("f", 64)
		policy.Capture.Scope.KeyID = "rb-data-" + op
		policy.Capture.Scope.SnapshotID = "rb-" + op
		policy.Capture.GraphID = strings.Repeat("a", 64)
		policy.GraphID = policy.Capture.GraphID
		policy.Capture.PolicyEpoch = 2
		policy.RemotePolicyEpoch = 2
		policy.AllowRestore = false
		window = &snapshotstream.StagedBaselineWindow{OperationID: op, IssuedAt: policy.IssuedAt, ExpiresAt: policy.ExpiresAt}
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(append([]byte(nodeBaselinePolicyDomain), raw...))
	sig, err := ecdsa.SignASN1(rand.Reader, ownerKey, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	file, err := json.Marshal(signedNodeBaselinePolicy{Policy: raw, Signature: sig})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, nodeBaselinePolicyFile), file, 0600); err != nil {
		t.Fatal(err)
	}
	captures := 0

	revoked := false
	b := &nodeBaselineBindings{
		PolicyAuthority:     func(context.Context, *nodeclient.Session) (*ecdsa.PublicKey, error) { return &ownerKey.PublicKey, nil },
		StagedReceiptWindow: window,
		VerifyStagedChunkLocal: func(_ context.Context, _ *nodeclient.Session, p nodeBaselinePolicy) error {
			localChecks.Add(1)
			if p != policy || revoked {
				return errBaselinePolicy
			}
			return nil
		},
		VerifyCurrent: func(_ context.Context, _ *nodeclient.Session, p nodeBaselinePolicy) error {
			fullChecks.Add(1)
			if p != policy || revoked {
				return errBaselinePolicy
			}
			return nil
		},
		WithSourceFence: func(ctx context.Context, _ *nodeclient.Session, p nodeBaselinePolicy, run func(context.Context, func(context.Context) error) error) error {
			if p != policy {
				return errBaselinePolicy
			}
			captures++
			return run(ctx, func(context.Context) error { return nil })
		},
		ResolveCodec: func(_ context.Context, _ *nodeclient.Session, p nodeBaselinePolicy) (unwrappedNodeBaselineCodec, error) {
			return unwrappedNodeBaselineCodec{Codec: codec, Scope: p.Capture.Scope, Generation: p.Capture.Generation, KeyEpoch: p.Capture.KeyEpoch, WrappedKeyRef: p.WrappedKeyRef, RecoveryFingerprint: p.RecoveryFingerprint}, nil
		},
		ReceiptAuthority: func(context.Context, *nodeclient.Session, nodeBaselinePolicy) (*ecdsa.PublicKey, error) {
			return &receiptKey.PublicKey, nil
		},
		PrivateHTTPClient: func(context.Context, *nodeclient.Session, nodeBaselinePolicy) (*http.Client, error) {
			return server.Client(), nil
		},
	}
	negativeFull := int32(0)
	negativeLocal := int32(0)
	if staged {
		if e := run("backup-baseline", b); e == nil || receipt != nil || uploads != 0 {
			t.Fatal("provider revocation not enforced", e)
		}
		negativeFull = fullChecks.Load()
		negativeLocal = localChecks.Load()
		providerReject = false
	}
	if err := run("backup-baseline", b); err != nil {
		t.Fatalf("native compact resume failed: %v", err)
	}
	if !strings.Contains(out.String(), "R2 chunks verified:") || !strings.Contains(out.String(), "(receipt pending)") {
		t.Fatal("missing verified chunk progress")
	}
	if captures != 1 || !lost || !lostRange || uploads != len(manifest.ChunkSHA256s) || batches < 1 {
		t.Fatalf("unexpected initial capture: %d %v %d", captures, lost, uploads)
	}
	healthyFull := fullChecks.Load() - negativeFull
	healthyLocal := localChecks.Load() - negativeLocal
	before := uploads
	if err := run("backup-baseline", b); err != nil {
		t.Fatal(err)
	}
	if captures != 1 || uploads != before {
		t.Fatal("retry recaptured or uploaded again")
	}
	seq := sequence
	if err := run("backup-baseline", b); err != nil || sequence != seq {
		t.Fatal("durable ACK retried network")
	}
	// Physical setup and signed provisioning must read the actual historical
	// journal emitted by backup-baseline, with no synthetic ack alias.
	dir, err := os.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	j, err := baselineJournal(dir, policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, j.name("receipt"))); err != nil {
		t.Fatal("native receipt record absent", err)
	}
	if _, err := os.Stat(filepath.Join(state, j.name("ack"))); !os.IsNotExist(err) {
		t.Fatal("unexpected synthetic ack alias")
	}
	preparedPhysical, ackPhysical, err := readAcknowledgedBaseline(j, policy, &receiptKey.PublicKey)
	if err != nil || preparedPhysical.ManifestSHA256 != manifestDigest || ackPhysical.ManifestSHA256 != manifestDigest {
		t.Fatal("physical chain could not use real acknowledged baseline", err)
	}
	originalReceipt, _ := json.Marshal(receipt)
	actualReceipt, _ := json.Marshal(ackPhysical.Receipt)
	if !bytes.Equal(originalReceipt, actualReceipt) || provisioningHash(originalReceipt) != provisioningHash(actualReceipt) {
		t.Fatal("physical root digest differs from actual provider receipt")
	}
	if _, _, err := readAcknowledgedBaseline(j, policy, &ownerKey.PublicKey); err == nil {
		t.Fatal("mismatched receipt signer accepted")
	}
	if staged {
		if len(manifest.ChunkSHA256s) != 154 || fullChecks.Load() >= 50 || localChecks.Load() < int32((len(manifest.ChunkSHA256s)+3)/4) || captures != 1 || renewed != 0 || restored != 0 {
			t.Fatalf("staged budget: chunks=%d full=%d local=%d", len(manifest.ChunkSHA256s), fullChecks.Load(), localChecks.Load())
		}
		t.Logf("staged actual proofs=%d chunks=%d full=%d local=%d; denied full/local=%d/%d, healthy full/local=%d/%d, durable ACK full/local=%d/%d; boundary requests=%d chunk batches=%d",
			sequence, len(manifest.ChunkSHA256s), fullChecks.Load(), localChecks.Load(), negativeFull, negativeLocal, healthyFull,
			healthyLocal, fullChecks.Load()-negativeFull-healthyFull, localChecks.Load()-negativeLocal-healthyLocal, boundaryRequests, chunkRequests)
		return
	}
	if err := run("restore-baseline", b); err != nil {
		t.Fatal(err)
	}
	if renewed != 1 || restored != uploads {
		t.Fatalf("recipient renew/read: %d/%d/%d", renewed, restored, uploads)
	}
	dstPath := filepath.Join(policy.RecoveryTarget, "snapshot.sqlite")
	u := url.URL{Scheme: "file", Path: dstPath, RawQuery: "mode=ro&immutable=1"}
	dst, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	var n int64
	if err := dst.QueryRow("SELECT length(data) FROM fixture WHERE id=1").Scan(&n); err != nil || n != 2097152 {
		t.Fatal("detached recovered data differs")
	}
	if err := db.QueryRow("SELECT length(data) FROM fixture WHERE id=1").Scan(&n); err != nil || n != 2097152 {
		t.Fatal("live source changed")
	}
	seq = sequence
	if err := run("restore-baseline", b); err != nil || sequence != seq {
		t.Fatal("verified independent recovery checkpoint retried network")
	}
	revoked = true
	if err := run("restore-baseline", b); err == nil || sequence != seq {
		t.Fatal("revoked policy accepted")
	}
	revoked = false
	bad := policy
	bad.Revision = "changed-without-signature"
	raw, _ = json.Marshal(bad)
	file, _ = json.Marshal(signedNodeBaselinePolicy{Policy: raw, Signature: sig})
	if err := os.WriteFile(filepath.Join(state, nodeBaselinePolicyFile), file, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("backup-baseline", b); err == nil || sequence != seq {
		t.Fatal("tampered owner policy accepted")
	}
	if strings.Contains(out.String(), ticket) || strings.Contains(out.String(), bearer) || strings.Contains(out.String(), sourcePath) {
		t.Fatal("secret or local data path reported")
	}
	t.Logf("actual enrolled proof sequences=%d; capture=%d uploads=%d restore reads=%d", sequence, captures, uploads, restored)
}
