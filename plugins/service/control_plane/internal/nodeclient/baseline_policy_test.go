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

func TestBaselinePolicyExactProofAndGraph(t *testing.T) {
	device := newKey(t)
	token := tokenOfByte(6)
	seq := uint64(0)
	calls := 0
	head := uint64(0)
	epoch := uint64(1)
	wrongGraph := false
	denied := false
	graph := strings.Repeat("c", 64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/chunks/verify_policy" || r.Method != "POST" || r.ContentLength != 0 || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("unexpected policy route")
			w.WriteHeader(403)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if len(b) != 0 {
			t.Error("policy read had body")
		}
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		credRaw, e2 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Credential"))
		var i chunkwire.BaselinePolicyIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if err != nil || e2 != nil || json.Unmarshal(raw, &i) != nil || json.Unmarshal(credRaw, &c) != nil || !i.Valid() || i.GraphID != graph || c.NodeID != "node" || c.Token != token || c.Sequence != seq+1 {
			t.Error("invalid exact proof input")
			w.WriteHeader(403)
			return
		}
		canonical, _ := json.Marshal(i)
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, c.Token, c.Sequence, raw)
		sum := sha256.Sum256(input)
		sig, err := base64.RawURLEncoding.DecodeString(c.Proof)
		if !bytes.Equal(canonical, raw) || err != nil || len(sig) != 64 || !ecdsa.Verify(&device.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("invalid proof signature")
			w.WriteHeader(403)
			return
		}
		seq = c.Sequence
		if denied {
			w.WriteHeader(403)
			return
		}
		gid := i.GraphID
		if wrongGraph {
			gid = strings.Repeat("d", 64)
		}
		w.Header().Set("Content-Type", "application/json")
		out := chunkwire.BaselinePolicyResponse{Current: true, Workspace: i.Workspace, Dataset: i.Dataset, Sender: i.Sender, Receiver: i.Receiver, KeyID: i.KeyID, KeyEpoch: i.KeyEpoch, Generation: i.Generation, RecoveryFingerprint: i.RecoveryFingerprint, EnvelopeSHA256: i.EnvelopeSHA256, Mode: i.Mode, GraphID: gid, HeadGeneration: head, PolicyEpoch: epoch}
		// Exact canonical response, as private Worker JSON.stringify emits.
		encoded, _ := json.Marshal(out)
		w.Write(encoded)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	i := chunkwire.BaselinePolicyIntent{Action: chunkwire.VerifyBaselinePolicy, Workspace: testWorkspace, ActorNode: "node", Dataset: "all", Sender: "node", Receiver: "node", KeyID: "fixture", KeyEpoch: 1, Generation: 1, RecoveryFingerprint: strings.Repeat("a", 64), EnvelopeSHA256: strings.Repeat("b", 64), Mode: "backup", GraphID: graph, PolicyEpoch: 1}
	if err := session.VerifyBaselinePolicy(t.Context(), i); err != nil {
		t.Fatal(err)
	}
	head = 1
	if err := session.VerifyBaselinePolicy(t.Context(), i); err != nil {
		t.Fatal("committed backup retry:", err)
	}
	i.Mode = "restore"
	if err := session.VerifyBaselinePolicy(t.Context(), i); err != nil {
		t.Fatal(err)
	}
	head = 0
	if err := session.VerifyBaselinePolicy(t.Context(), i); err == nil {
		t.Fatal("stale restore allowed")
	}
	head = 1
	wrongGraph = true
	if err := session.VerifyBaselinePolicy(t.Context(), i); err == nil {
		t.Fatal("wrong production graph accepted")
	}
	wrongGraph = false
	epoch = 2
	if err := session.VerifyBaselinePolicy(t.Context(), i); err == nil {
		t.Fatal("changed remote policy epoch accepted")
	}
	epoch = 1
	changed := i
	changed.PolicyEpoch = 0
	if err := session.VerifyBaselinePolicy(t.Context(), changed); err == nil {
		t.Fatal("unbound policy epoch accepted")
	}
	denied = true
	if err := session.VerifyBaselinePolicy(t.Context(), i); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("revocation denial not diagnosed safely: %v", err)
	}
	if _, err := session.SessionBaselineHTTPClient(server.URL + "/other"); err == nil {
		t.Fatal("unpinned path admitted")
	}
	httpClient, err := session.SessionBaselineHTTPClient(server.URL + "/v1/chunks")
	if err != nil {
		t.Fatal(err)
	}
	before := calls
	req, _ := http.NewRequest("POST", server.URL+"/v1/chunks/unrelated", nil)
	if _, err := httpClient.Do(req); err == nil || calls != before {
		t.Fatal("unrelated action reached network")
	}
}
