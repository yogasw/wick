package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
)

func TestStageKMSRegistrationExactEnrolledProof(t *testing.T) {
	device := newKey(t)
	token := tokenOfByte(9)
	cipher := bytes.Repeat([]byte{42}, 1200)
	encoded := base64.RawURLEncoding.EncodeToString(cipher)
	bundle := sha256.Sum256(cipher)
	var pkg pqwrap.RegistrationPackage
	var seq uint64
	wrong := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/kms-unlock/register" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong registration route")
			w.WriteHeader(403)
			return
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(r.Header.Get("Wick-KMS-Intent"))
		credential, err2 := base64.RawURLEncoding.Strict().DecodeString(r.Header.Get("Wick-KMS-Credential"))
		var i pqwrap.RegistrationIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if err != nil || err2 != nil || json.Unmarshal(raw, &i) != nil ||
			json.Unmarshal(credential, &c) != nil || !reflect.DeepEqual(i, pkg.Intent) {
			t.Error("invalid registration proof")
			w.WriteHeader(403)
			return
		}
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, token, seq+1, raw)
		sum := sha256.Sum256(input)
		sig, err := base64.RawURLEncoding.Strict().DecodeString(c.Proof)
		if c.Token != token || c.Sequence != seq+1 || c.NodeID != "node" || err != nil || len(sig) != 64 ||
			!ecdsa.Verify(&device.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("proof did not bind registration")
			w.WriteHeader(403)
			return
		}
		seq++
		body, err := io.ReadAll(r.Body)
		want, _ := json.Marshal(pkg.EncryptedBundles)
		if err != nil || !bytes.Equal(body, want) {
			t.Error("wrong ciphertext")
			w.WriteHeader(403)
			return
		}
		p := i.Proposal
		if wrong {
			p.Node = "other"
		}
		_ = json.NewEncoder(w).Encode(KMSRegistrationCandidate{Proposal: p, ExpiresAt: time.Now().Add(time.Minute).UnixMilli()})
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := base64.RawURLEncoding.Strict().DecodeString(client.device.fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	proposal := pqwrap.RegistrationProposal{Workspace: testWorkspace, Node: "node", Recipient: hex.EncodeToString(fp),
		KeyID: strings.Repeat("b", 64), KeyEpoch: 1, Bundles: map[string]string{"core": hex.EncodeToString(bundle[:])}}
	pkg = pqwrap.RegistrationPackage{
		Intent:           pqwrap.RegistrationIntent{Action: "stage_kms_registration", Workspace: testWorkspace, ActorNode: "node", Proposal: proposal},
		EncryptedBundles: map[string]string{"core": encoded},
	}
	s := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	if result, err := s.StageKMSRegistration(t.Context(), pkg); err != nil || !reflect.DeepEqual(result.Proposal, proposal) {
		t.Fatalf("candidate not confirmed: %v", err)
	}
	wrong = true
	if _, err := s.StageKMSRegistration(t.Context(), pkg); err == nil {
		t.Fatal("accepted response for another node")
	}
	pkg.EncryptedBundles["core"] = strings.Repeat("A", 1600)
	if _, err := s.StageKMSRegistration(t.Context(), pkg); err == nil || seq != 2 {
		t.Fatal("sent altered encrypted bundle")
	}
}
