package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/hpke"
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
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestRecoveryEnvelopePrivateHTTPS(t *testing.T) {
	ctx := t.Context()
	device := newKey(t)
	recipient, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := sha256.Sum256(recipient.PublicKey().Bytes())
	scope := snapshotstream.ChunkKeyScope{Workspace: testWorkspace, Dataset: "fixture", Sender: "node", Receiver: "node", KeyID: "fixture-key", KeyEpoch: 1, RecoveryFingerprint: hex.EncodeToString(fingerprint[:])}
	rawKey := bytes.Repeat([]byte{91}, 32)
	delta, wrapped, err := snapshotstream.PrepareDeltaRecoveryEnvelope(scope, rawKey, recipient.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	h, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	snap, wrappedSnapshot, err := snapshotstream.PrepareSnapshotRecoveryEnvelope(scope, recipient.PublicKey().Bytes(), h)
	if err != nil {
		t.Fatal(err)
	}
	token := tokenOfByte(7)
	proofSeq := uint64(0)
	requests := 0
	stores := 0
	lost := true
	badRead := false
	codedRead := false
	unknownLength := false
	badReceipt := false
	redirect := false
	objects := map[string][]byte{}
	approved := map[string]string{"delta": delta.EnvelopeSHA256, "snapshot": snap.EnvelopeSHA256}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("missing identity negotiation")
		}
		if r.URL.Path == "/leak" {
			t.Error("credential followed redirect")
			return
		}
		body, err := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Key-Intent"))
		credRaw, err2 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Key-Credential"))
		var i chunkwire.KeyEnvelopeIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if err != nil || err2 != nil || json.Unmarshal(body, &i) != nil || json.Unmarshal(credRaw, &c) != nil || !i.Valid() || i.ActorNode != "node" || c.NodeID != "node" || c.Token != token || c.Sequence <= proofSeq {
			t.Error("invalid enrolled envelope proof")
			w.WriteHeader(401)
			return
		}
		normalized, _ := json.Marshal(i)
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, c.Token, c.Sequence, body)
		digest := sha256.Sum256(input)
		sig, err := base64.RawURLEncoding.DecodeString(c.Proof)
		if !bytes.Equal(normalized, body) || err != nil || len(sig) != 64 || !ecdsa.Verify(&device.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) || r.URL.Path != snapshotstream.KeyEnvelopePath+"/"+i.Action {
			t.Error("invalid exact signed intent")
			w.WriteHeader(401)
			return
		}
		proofSeq = c.Sequence
		if approved[i.Purpose] != i.EnvelopeSHA256 || i.RecoveryFingerprint != scope.RecoveryFingerprint || i.KeyEpoch != scope.KeyEpoch || i.KeyID != scope.KeyID || i.Dataset != scope.Dataset {
			w.WriteHeader(404)
			return
		}
		if redirect {
			w.Header().Set("Location", "/leak")
			w.WriteHeader(302)
			return
		}
		if i.Action == chunkwire.ReadKeyEnvelope {
			if r.Method != "POST" || r.ContentLength != 0 {
				t.Error("read had body")
				w.WriteHeader(400)
				return
			}
			object, ok := objects[i.Purpose]
			if !ok {
				w.Header().Set("Wick-Key-Status", "absent")
				w.WriteHeader(404)
				return
			}
			if badRead {
				object = bytes.Clone(object)
				object[0] ^= 1
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			if codedRead {
				w.Header().Set("Content-Encoding", "gzip")
			}
			if unknownLength {
				w.(http.Flusher).Flush()
			} else {
				w.Header().Set("Content-Length", fmt.Sprint(len(object)))
			}
			w.Write(object)
			return
		}
		if r.Method != "PUT" || r.Header.Get("Content-Type") != "application/octet-stream" || r.ContentLength < 1024 || r.ContentLength > 16<<10 {
			t.Error("invalid store")
			w.WriteHeader(400)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 16<<10+1))
		h := sha256.Sum256(data)
		if err != nil || r.ContentLength != int64(len(data)) || hex.EncodeToString(h[:]) != i.EnvelopeSHA256 || bytes.Contains(data, rawKey) {
			t.Error("wrong or raw envelope bytes")
			w.WriteHeader(400)
			return
		}
		previous, exists := objects[i.Purpose]
		if exists && !bytes.Equal(previous, data) {
			t.Error("retry resealed envelope")
			w.WriteHeader(409)
			return
		}
		if !exists {
			objects[i.Purpose] = data
			stores++
		}
		if lost {
			lost = false
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if badReceipt {
			json.NewEncoder(w).Encode(map[string]any{"envelopeSHA256": i.EnvelopeSHA256})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"envelopeSHA256": i.EnvelopeSHA256, "stored": true, "created": !exists})
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if err != nil {
		t.Fatal(err)
	}
	state, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "counter.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	seq, err := NewSQLiteSequences(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	if err := seq.Initialize(ctx, testWorkspace, "node"); err != nil {
		t.Fatal(err)
	}
	session := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: seq, gate: make(chan struct{}, 1)}
	transport, err := NewSessionKeyEnvelopeTransport(session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.Read(ctx, delta); !errors.Is(err, snapshotstream.ErrKeyEnvelopeAbsent) || stores != 0 {
		t.Fatalf("authorized missing: %v", err)
	}
	wrong := delta
	wrong.EnvelopeSHA256 = strings.Repeat("a", 64)
	if _, err := transport.Read(ctx, wrong); err == nil || errors.Is(err, snapshotstream.ErrKeyEnvelopeAbsent) {
		t.Fatalf("ordinary 404 was absence: %v", err)
	}
	before := requests
	rawDigest := sha256.Sum256(rawKey)
	wrong.EnvelopeSHA256 = hex.EncodeToString(rawDigest[:])
	if _, err := transport.Publish(ctx, wrong, rawKey); err == nil || requests != before {
		t.Fatal("raw key accepted")
	}
	wrong = delta
	wrong.KeyScope.Sender = "other"
	if _, err := transport.Publish(ctx, wrong, wrapped); err == nil || requests != before {
		t.Fatal("foreign sender proof accepted")
	}
	if _, err := transport.Publish(ctx, delta, wrapped); err == nil || stores != 1 {
		t.Fatalf("ambiguous store: %v", err)
	}
	before = requests
	if _, err := transport.Publish(ctx, delta, wrapped); err == nil || requests != before || stores != 1 {
		t.Fatal("cooling retry reached private storage")
	}
	expireGateBackoffForTest(t, client)
	if created, err := transport.Publish(ctx, delta, wrapped); err != nil || created || stores != 1 {
		t.Fatalf("exact retry: %v %v", created, err)
	}
	read, err := transport.Read(ctx, delta)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := snapshotstream.OpenDeltaRecoveryEnvelope(delta, read, recipient)
	if err != nil || !bytes.Equal(recovered, rawKey) {
		t.Fatal("delta recovery mismatch")
	}
	if created, err := transport.Publish(ctx, snap, wrappedSnapshot); err != nil || !created || stores != 2 {
		t.Fatalf("snapshot store: %v %v", created, err)
	}
	read, err = transport.Read(ctx, snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotstream.OpenSnapshotRecoveryEnvelope(snap, read, recipient); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotstream.OpenDeltaRecoveryEnvelope(snap, read, recipient); err == nil {
		t.Fatal("snapshot used as delta key")
	}
	badRead = true
	if _, err := transport.Read(ctx, delta); err == nil {
		t.Fatal("tampered response accepted")
	} else if status, class := snapshotstream.KeyEnvelopeDiagnostic(err); status != 200 || class != "digest_mismatch" {
		t.Fatalf("incorrect digest diagnostic: %d %s", status, class)
	}
	badRead = false
	codedRead = true
	if _, err := transport.Read(ctx, delta); err == nil {
		t.Fatal("encoded response accepted")
	} else if status, class := snapshotstream.KeyEnvelopeDiagnostic(err); status != 200 || class != "response_encoding" {
		t.Fatalf("incorrect encoding diagnostic: %d %s", status, class)
	}
	codedRead = false
	unknownLength = true
	if _, err := transport.Read(ctx, delta); err == nil {
		t.Fatal("unknown length accepted")
	} else if status, class := snapshotstream.KeyEnvelopeDiagnostic(err); status != 200 || class != "response_length" {
		t.Fatalf("incorrect length diagnostic: %d %s", status, class)
	}
	unknownLength = false
	badReceipt = true
	if _, err := transport.Publish(ctx, delta, wrapped); err == nil {
		t.Fatal("incomplete receipt accepted")
	} else if status, class := snapshotstream.KeyEnvelopeDiagnostic(err); status != 200 || class != "receipt_mismatch" {
		t.Fatalf("incorrect receipt diagnostic: %d %s", status, class)
	}
	badReceipt = false
	redirect = true
	before = requests
	if _, err := transport.Read(ctx, delta); err == nil || requests != before+1 {
		t.Fatal("redirect followed")
	}
}
