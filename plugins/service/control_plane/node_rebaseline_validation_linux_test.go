//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

type validationFixtureTransport struct {
	manifest         nodeclient.JoinR2Manifest
	envelope         []byte
	chunks           [][]byte
	corrupt, revoked bool
	calls            int
	onManifest       func(int)
}

func (f *validationFixtureTransport) ReadRebaselineValidationManifest(_ context.Context, _ nodeclient.VerifiedRebaselineValidationPermit) (nodeclient.JoinR2Manifest, error) {
	f.calls++
	if f.onManifest != nil {
		f.onManifest(f.calls)
	}
	if f.revoked {
		return nodeclient.JoinR2Manifest{}, errors.New("fixture revoked")
	}
	return f.manifest, nil
}
func (f *validationFixtureTransport) ReadRebaselineValidationEnvelope(_ context.Context, _ nodeclient.VerifiedRebaselineValidationPermit) ([]byte, error) {
	if f.revoked {
		return nil, errors.New("fixture revoked")
	}
	return bytes.Clone(f.envelope), nil
}
func (f *validationFixtureTransport) ReadRebaselineValidationChunk(_ context.Context, _ nodeclient.VerifiedRebaselineValidationPermit, k snapshotstream.ImmutableChunkRequest) ([]byte, error) {
	if f.revoked || k.Index < 0 || k.Index >= len(f.chunks) {
		return nil, errors.New("fixture revoked or invalid chunk")
	}
	b := bytes.Clone(f.chunks[k.Index])
	if f.corrupt {
		b[0] ^= 1
	}
	return b, nil
}

type validationFixtureSequence struct{ n uint64 }

func (s *validationFixtureSequence) Next(context.Context, string, string) (uint64, error) {
	s.n++
	return s.n, nil
}
func validationFixtureDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestRebaselineDetachedNativeValidation(t *testing.T) {
	ctx := t.Context()
	// This is all synthetic. A real native validation must use an actual
	// writable protected memory mount; do not bypass its kernel checks.
	scratch, cleanup, e := r2JoinScratchChecked("/dev/shm", 1<<20)
	if e != nil {
		t.Skip("writable protected tmpfs unavailable")
	}
	if e = cleanup(); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Lstat(scratch); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("checked scratch not removed")
	}
	scratchRoot, e := os.MkdirTemp("/dev/shm", "wick-validator-fixture-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(scratchRoot)
	// Cache and local synthetic DB/keys stay on actual disk, separate from scratch.
	base, e := os.MkdirTemp(".", "validator-fixture-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(base)
	base, e = filepath.Abs(base)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(base, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("HOME", base)
	newKey := func() *ecdsa.PrivateKey {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		return k
	}
	owner, receiptKey, device := newKey(), newKey(), newKey()
	fp, e := nodeclient.Fingerprint(&device.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	recovery, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		t.Fatal(e)
	}
	recfp := validationFixtureDigest(recovery.PublicKey().Bytes())
	recoveryPath := filepath.Join(base, "recovery.private")
	recoveryBytes, e := recovery.Bytes()
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(recoveryPath, recoveryBytes, 0600); e != nil {
		t.Fatal(e)
	}
	receiptPath := filepath.Join(base, "receipt.der")
	der, e := x509.MarshalPKIXPublicKey(&receiptKey.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(receiptPath, der, 0600); e != nil {
		t.Fatal(e)
	}
	workspace, source, validator, graph := "lab", "source", "validator", strings.Repeat("a", 64)
	client, e := nodeclient.NewWithDeviceProof("https://validator.example", workspace, nil, device)
	if e != nil {
		t.Fatal(e)
	}
	key := make([]byte, 32)
	if _, e = rand.Read(key); e != nil {
		t.Fatal(e)
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		t.Fatal(e)
	}
	aead, e := cipher.NewGCMWithRandomNonce(block)
	if e != nil {
		t.Fatal(e)
	}
	aad, e := json.Marshal([]string{"wick-control-plane:node-session:v1", "https://validator.example", workspace, validator, "linux", fp, "wick-control-plane:node-request:v1"})
	if e != nil {
		t.Fatal(e)
	}
	sealed := aead.Seal(nil, nil, make([]byte, 32), aad)
	session, e := client.ResumeSession(key, sealed, nodeclient.SessionIdentity{NodeID: validator, Platform: "linux", Device: &device.PublicKey}, &validationFixtureSequence{})
	if e != nil {
		t.Fatal(e)
	}
	s := pairingStatus{Workspace: workspace, NodeID: validator, State: filepath.Join(base, "state"), Credential: filepath.Join(base, "credential")}
	trust := r2JoinTrust{Workspace: workspace, Graph: graph, Node: validator, RecoveryFingerprint: recfp, RecoveryPrivatePath: recoveryPath, ReceiptPublicPath: receiptPath, PermitDirectory: filepath.Join(base, "permit")}
	for no, which := range []string{"good", "corrupt", "schema", "foreign-key", "revoked", "cleanup", "expired", "bulk", "bulk-corrupt", "bulk-unsupported"} {
		t.Run(which, func(t *testing.T) {
			op := strings.Repeat(string(rune('1'+no)), 64)
			dbPath := filepath.Join(base, which+".sqlite")
			db, e := sql.Open("sqlite", dbPath)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = db.Exec(`PRAGMA foreign_keys=OFF; CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE child(pid INTEGER REFERENCES parent(id)); INSERT INTO parent VALUES(1);`); e != nil {
				t.Fatal(e)
			}
			if which == "foreign-key" {
				if _, e = db.Exec("INSERT INTO child VALUES(99)"); e != nil {
					t.Fatal(e)
				}
			} else if _, e = db.Exec("INSERT INTO child VALUES(1)"); e != nil {
				t.Fatal(e)
			}
			schema, e := snapshot.OfflineSchemaDigest(ctx, db)
			if e != nil {
				t.Fatal(e)
			}
			if e = db.Close(); e != nil {
				t.Fatal(e)
			}
			plaintext, e := os.ReadFile(dbPath)
			if e != nil {
				t.Fatal(e)
			}
			h, e := snapshotstream.NewKeyset()
			if e != nil {
				t.Fatal(e)
			}
			codec, e := snapshotstream.New(h, int64(len(plaintext)))
			if e != nil {
				t.Fatal(e)
			}
			scope := snapshotstream.Scope{Workspace: workspace, Sender: source, Receiver: source, Dataset: "all", SnapshotID: "rb-" + op, KeyID: "rb-data-" + op, PlainBytes: int64(len(plaintext))}
			var ciphertext bytes.Buffer
			if e = codec.Seal(ctx, &ciphertext, bytes.NewReader(plaintext), scope); e != nil {
				t.Fatal(e)
			}
			m := snapshotstream.ChunkManifest{Format: snapshotstream.Format, Workspace: workspace, Sender: source,
				Receiver: source, Dataset: "all", SnapshotID: scope.SnapshotID, KeyID: scope.KeyID, KeyEpoch: 3, Generation: 1,
				PlainBytes: scope.PlainBytes, CipherBytes: int64(ciphertext.Len()),
				CipherSHA256: validationFixtureDigest(ciphertext.Bytes()), GraphID: graph, PolicyEpoch: 3}
			transport := &validationFixtureTransport{}
			for data := ciphertext.Bytes(); len(data) > 0; {
				n := min(len(data), snapshotstream.ChunkBytes)
				chunk := bytes.Clone(data[:n])
				transport.chunks = append(transport.chunks, chunk)
				m.ChunkSHA256s = append(m.ChunkSHA256s, validationFixtureDigest(chunk))
				data = data[n:]
			}
			manifestJSON, e := json.Marshal(m)
			if e != nil {
				t.Fatal(e)
			}
			md := validationFixtureDigest(manifestJSON)
			now := time.Now()
			claims, e := json.Marshal([]any{"wick-chunk-receipt-v1", md, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, m.KeyEpoch, m.Generation, m.Generation - 1, m.PlainBytes, m.CipherBytes, m.CipherSHA256, now.Unix(), now.Add(time.Minute).Unix()})
			if e != nil {
				t.Fatal(e)
			}
			sum := sha256.Sum256(append([]byte("wick/snapshot-chunk-receipt/v1\x00"), claims...))
			sig, e := ecdsa.SignASN1(rand.Reader, receiptKey, sum[:])
			if e != nil {
				t.Fatal(e)
			}
			receipt := snapshotstream.ChunkReceipt{Signature: sig}
			if e = json.Unmarshal(claims, &receipt.Claims); e != nil {
				t.Fatal(e)
			}
			receiptJSON, e := json.Marshal(receipt)
			if e != nil {
				t.Fatal(e)
			}
			envScope, env, e := snapshotstream.PrepareSnapshotRecoveryEnvelope(snapshotstream.ChunkKeyScope{Workspace: workspace, Dataset: "all", Sender: source, Receiver: validator, KeyID: m.KeyID, KeyEpoch: 3, RecoveryFingerprint: recfp}, recovery.PublicKey().Bytes(), h)
			if e != nil {
				t.Fatal(e)
			}
			transport.envelope = env
			transport.manifest = nodeclient.JoinR2Manifest{Manifest: m, Receipt: receipt, EnvelopeDigest: envScope.EnvelopeSHA256}
			if which == "schema" {
				schema = strings.Repeat("f", 64)
			}
			body := nodeclient.RebaselineValidationBody{Version: 1, Audience: "wick-control-plane-rebaseline-validation-v1", OperationID: op, ProposalSHA256: strings.Repeat("d", 64), Workspace: workspace, SourceNode: source,
				Validator: nodeclient.RebaselineValidator{NodeID: validator, ProofFingerprint: fp, RecoveryFingerprint: recfp,
					Mode: "detached-r2-restore-v1"}, GraphID: graph, ManifestSHA256: md,
				ReceiptSHA256: validationFixtureDigest(receiptJSON), SnapshotID: m.SnapshotID, KeyID: m.KeyID, KeyEpoch: m.KeyEpoch,
				PolicyEpoch: m.PolicyEpoch, Generation: m.Generation, SchemaSHA256: schema,
				RecipientEnvelopeSHA256: envScope.EnvelopeSHA256, ExpiresAt: now.Add(time.Minute).Unix()}
			if which == "expired" {
				body.ExpiresAt = now.Add(2 * time.Second).Unix()
			}
			raw, e := json.Marshal(body)
			if e != nil {
				t.Fatal(e)
			}
			sum = sha256.Sum256(append([]byte("wick/control-plane-rebaseline-validation/v1\x00"), raw...))
			r, ss, e := ecdsa.Sign(rand.Reader, owner, sum[:])
			if e != nil {
				t.Fatal(e)
			}
			wire := make([]byte, 64)
			r.FillBytes(wire[:32])
			ss.FillBytes(wire[32:])
			permit, e := nodeclient.VerifyRebaselineValidationPermit(nodeclient.SignedRebaselineValidationPermit{Body: body, Signature: base64.RawURLEncoding.EncodeToString(wire)}, &owner.PublicKey, workspace, graph, validator, fp, recfp, now)
			if e != nil {
				t.Fatal(e)
			}
			transport.corrupt = which == "corrupt"
			if which == "revoked" {
				transport.onManifest = func(n int) {
					if n >= 2 {
						transport.revoked = true
					}
				}
			}
			if which == "expired" {
				transport.onManifest = func(n int) {
					if n == 2 {
						time.Sleep(time.Until(time.Unix(body.ExpiresAt, 0)) + 100*time.Millisecond)
					}
				}
			}
			if which == "cleanup" {
				transport.onManifest = func(n int) {
					if n != 2 {
						return
					}
					children, e := os.ReadDir(scratchRoot)
					if e != nil || len(children) != 1 {
						t.Fatal("missing detached scratch")
					}
					d := filepath.Join(scratchRoot, children[0].Name())
					if e = os.Rename(d, d+".displaced"); e != nil {
						t.Fatal(e)
					}
				}
			}
			var tr rebaselineValidationTransport = transport
			var bulk *validationBulkFixture
			if strings.HasPrefix(which, "bulk") {
				bulk = &validationBulkFixture{validationFixtureTransport: transport, corrupt: which == "bulk-corrupt", unsupported: which == "bulk-unsupported"}
				tr = bulk
			}
			proof, _, e := validateRebaselineDetachedTick(ctx, s, trust, permit, session, tr, scratchRoot)
			switch {
			case which == "bulk" && (bulk.opens != 1 || bulk.ranges == 0):
				t.Fatalf("bulk path not used: opens=%d ranges=%d", bulk.opens, bulk.ranges)
			case which == "bulk-unsupported" && bulk.ranges != 0:
				t.Fatal("unsupported bulk route was read")
			}
			if which == "good" || which == "bulk" || which == "bulk-unsupported" {
				if e != nil || proof == nil || !proof.Body.ScratchCleaned || proof.Body.LiveInstall {
					t.Fatalf("detached validation failed: %v", e)
				}
				retry, _, e := validateRebaselineDetachedTick(ctx, s, trust, permit, session, tr, scratchRoot)
				if e != nil || retry == nil || *retry != *proof {
					t.Fatal("exact retained proof retry failed", e)
				}
				transport.revoked = true
				if retry, _, e = validateRebaselineDetachedTick(ctx, s, trust, permit, session, tr, scratchRoot); e == nil || retry != nil {
					t.Fatal("retained proof bypassed fresh revocation")
				}
			} else if e == nil || proof != nil {
				t.Fatalf("failed synthetic validation signed proof: %s, %v", which, e)
			}
			original, e := os.ReadFile(dbPath)
			if e != nil || !bytes.Equal(original, plaintext) {
				t.Fatal("source synthetic DB changed")
			}
			children, e := os.ReadDir(scratchRoot)
			if e != nil {
				t.Fatal(e)
			}
			if which != "cleanup" && len(children) != 0 {
				t.Fatalf("plaintext scratch retained: %v", children)
			}
			for _, child := range children {
				if e = os.RemoveAll(filepath.Join(scratchRoot, child.Name())); e != nil {
					t.Fatal(e)
				}
			}
		})
	}
}

// validationBulkFixture adds the bulk token/range reads on top of the
// per-chunk fixture, with a corrupt-chunk and an old-Gate (404) mode.
type validationBulkFixture struct {
	*validationFixtureTransport
	corrupt, unsupported bool
	mu                   sync.Mutex
	opens, ranges        int
}

func (f *validationBulkFixture) OpenRebaselineValidationBulk(_ context.Context, v nodeclient.VerifiedRebaselineValidationPermit) (*nodeclient.RebaselineValidationBulk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unsupported {
		return nil, errors.New("rebaseline validation unavailable: open_bulk_response status=404")
	}
	f.opens++
	return &nodeclient.RebaselineValidationBulk{Token: strings.Repeat("Q", 43), ExpiresAt: v.Body().ExpiresAt, MaxChunks: 8}, nil
}
func (f *validationBulkFixture) ReadRebaselineValidationChunks(ctx context.Context, v nodeclient.VerifiedRebaselineValidationPermit, _ *nodeclient.RebaselineValidationBulk, ks []snapshotstream.ImmutableChunkRequest) ([][]byte, error) {
	f.mu.Lock()
	f.ranges++
	f.mu.Unlock()
	out := make([][]byte, len(ks))
	for j, k := range ks {
		b, e := f.validationFixtureTransport.ReadRebaselineValidationChunk(ctx, v, k)
		if e != nil {
			return nil, e
		}
		if f.corrupt {
			b[len(b)-1] ^= 1
		}
		out[j] = b
	}
	return out, nil
}
