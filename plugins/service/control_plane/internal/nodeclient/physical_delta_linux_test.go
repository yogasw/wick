//go:build linux && !android

package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func TestPhysicalExactTLSProofAndAmbiguousRetry(t *testing.T) {
	device := newKey(t)
	authority := newKey(t)
	token := tokenOfByte(6)
	policy := sqlitepages.PhysicalWirePolicy{GraphID: strings.Repeat("a", 64), Epoch: 1}
	root := strings.Repeat("b", 64)
	scope := sqlitepages.DeltaScope{Workspace: testWorkspace, Sender: "node", Receiver: "node", Dataset: "sqlite-db", KeyID: "delta", KeyEpoch: 1, Generation: 2, RootReceiptSHA256: root, PreviousReceiptSHA256: root}
	body := bytes.Repeat([]byte{3}, 1024)
	pending := sqlitepages.PendingDelta{Scope: scope, Identity: sqlitepages.CipherIdentity{Bytes: int64(len(body)), SHA: sha256.Sum256(body)}}
	raw, err := sqlitepages.EncodePhysicalWireManifest(pending, policy)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	claims := []any{"wick-physical-delta-receipt-v1", hex.EncodeToString(digest[:]), scope.Workspace, scope.Sender, scope.Receiver, scope.Dataset, scope.KeyID, scope.KeyEpoch, policy.GraphID, policy.Epoch, root, root, scope.Generation, pending.Identity.Bytes, hex.EncodeToString(pending.Identity.SHA[:])}
	receiptBody, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(append([]byte("wick/physical-delta-receipt/v1\x00"), receiptBody...))
	r, s, err := ecdsa.Sign(rand.Reader, authority, h[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	receipt, err := json.Marshal(struct {
		Body      string `json:"body"`
		Signature string `json:"signature"`
	}{string(receiptBody), base64.RawURLEncoding.EncodeToString(sig)})
	if err != nil {
		t.Fatal(err)
	}
	var seq uint64
	var publishes int
	committed := false
	ordinary404 := false
	badReceipt := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		intentRaw, e1 := base64.RawURLEncoding.DecodeString(req.Header.Get("Wick-Physical-Intent"))
		credRaw, e2 := base64.RawURLEncoding.DecodeString(req.Header.Get("Wick-Physical-Credential"))
		var i physicalIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if e1 != nil || e2 != nil || json.Unmarshal(intentRaw, &i) != nil || json.Unmarshal(credRaw, &c) != nil || c.Token != token || c.NodeID != "node" || c.Sequence != seq+1 || i.Workspace != testWorkspace || i.ActorNode != "node" || req.Header.Get("Accept-Encoding") != "identity" {
			t.Error("invalid exact credential")
			w.WriteHeader(403)
			return
		}
		actual, e := json.Marshal(i)
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, c.Token, c.Sequence, intentRaw)
		sum := sha256.Sum256(input)
		signature, e3 := base64.RawURLEncoding.DecodeString(c.Proof)
		if e != nil || !bytes.Equal(actual, intentRaw) || e3 != nil || len(signature) != 64 || !ecdsa.Verify(&device.PublicKey, sum[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
			t.Error("invalid proof signature")
			w.WriteHeader(403)
			return
		}
		seq = c.Sequence
		content, e := io.ReadAll(req.Body)
		if e != nil {
			t.Error(e)
			w.WriteHeader(403)
			return
		}
		if req.URL.Path == physicalPath+"/publish" {
			manifest, e := base64.RawURLEncoding.DecodeString(req.Header.Get("Wick-Physical-Manifest"))
			if e != nil || !bytes.Equal(manifest, raw) || !bytes.Equal(content, body) || req.Method != "PUT" || i.Action != "publish" || i.ManifestSHA256 != hex.EncodeToString(digest[:]) {
				t.Error("wrong publication")
				w.WriteHeader(403)
				return
			}
			publishes++
			committed = true
			w.WriteHeader(503)
			return
		}
		sum = sha256.Sum256(content)
		if req.Method != "POST" || i.ManifestSHA256 != hex.EncodeToString(sum[:]) {
			t.Error("wrong read proof")
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == physicalPath+"/receipt" {
			if !bytes.Equal(content, raw) || i.Action != "receipt" {
				t.Errorf("bad receipt request")
				w.WriteHeader(403)
				return
			}
			if ordinary404 {
				w.WriteHeader(404)
				return
			}
			if !committed {
				w.Header().Set("Wick-Physical-Status", "absent")
				w.WriteHeader(404)
				w.Write([]byte(`{"status":"absent"}`))
				return
			}
			if badReceipt {
				w.Write([]byte(`{"body":"invalid","signature":"invalid"}`))
				return
			}
			w.Write(receipt)
			return
		}
		if req.URL.Path == physicalPath+"/status" && i.Action == "physical_delta_status" {
			out, _ := json.Marshal(PhysicalHead{Generation: 2, ReceiptSHA256: hex.EncodeToString(digest[:])})
			w.Write(out)
			return
		}
		w.WriteHeader(403)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	transport, err := NewPhysicalDeltaTransport(session, policy, &authority.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, e := transport.Lookup(t.Context(), pending); e != nil || got != nil {
		t.Fatalf("authenticated absence %v", e)
	}
	ordinary404 = true
	if _, e := transport.Lookup(t.Context(), pending); e == nil {
		t.Fatal("ordinary 404 treated as receipt absence")
	}
	ordinary404 = false
	if _, e := transport.Publish(t.Context(), pending, bytes.NewReader(body)); e == nil || publishes != 1 {
		t.Fatal("ambiguous response not retained")
	}
	if _, e := transport.Lookup(t.Context(), pending); e == nil || publishes != 1 {
		t.Fatal("receipt lookup bypassed cooling window")
	}
	expireGateBackoffForTest(t, client)
	if got, e := transport.Lookup(t.Context(), pending); e != nil || !bytes.Equal(got, receipt) || publishes != 1 {
		t.Fatalf("exact retry %v", e)
	}
	badReceipt = true
	if _, e := transport.Lookup(t.Context(), pending); e == nil {
		t.Fatal("unsigned receipt accepted")
	}
	badReceipt = false
	if head, e := transport.Status(t.Context(), scope); e != nil || head.Generation != 2 {
		t.Fatalf("exact read-only status: %v", e)
	}
}
