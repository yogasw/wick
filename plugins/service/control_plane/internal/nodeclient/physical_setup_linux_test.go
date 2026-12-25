//go:build linux && !android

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
	"testing"
)

func TestPhysicalSetupProofCandidateAndRead(t *testing.T) {
	key := newKey(t)
	token := tokenOfByte(6)
	proposal := []byte(`{"reviewed":"exact"}`)
	digest := PhysicalProposalSHA256(proposal)
	var seq uint64
	wrong := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/backup-setup/read" || r.Method != "POST" {
			t.Error("wrong path")
			w.WriteHeader(403)
			return
		}
		raw, e1 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		cred, e2 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Credential"))
		var i physicalSetupIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if e1 != nil || e2 != nil || json.Unmarshal(raw, &i) != nil || json.Unmarshal(cred, &c) != nil || c.NodeID != "node" || c.Token != token || c.Sequence != seq+1 || i.Workspace != testWorkspace || i.ActorNode != "node" || i.ProposalSHA256 != digest {
			t.Error("wrong exact proof")
			w.WriteHeader(403)
			return
		}
		canonical, e := json.Marshal(i)
		sig, e3 := base64.RawURLEncoding.DecodeString(c.Proof)
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, c.Token, c.Sequence, raw)
		h := sha256.Sum256(input)
		if e != nil || e3 != nil || len(sig) != 64 || !bytes.Equal(canonical, raw) || !ecdsa.Verify(&key.PublicKey, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("signature not verified")
			w.WriteHeader(403)
			return
		}
		seq = c.Sequence
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if i.Action == "propose_physical_setup" {
			if !bytes.Equal(body, proposal) || r.ContentLength != int64(len(body)) {
				t.Error("candidate bytes differ")
				w.WriteHeader(400)
				return
			}
			data, _ := json.Marshal(PhysicalSetupStatus{"awaiting-owner", digest})
			w.Write(data)
			return
		}
		if i.Action != "read_physical_setup" || len(body) != 0 {
			t.Error("invalid read")
			w.WriteHeader(400)
			return
		}
		node := "node"
		if wrong {
			node = "other"
		}
		data, _ := json.Marshal(PhysicalSetup{Workspace: testWorkspace, ActorNode: node, ProposalSHA256: digest, Provisioning: `{"signed":"fixture"}`})
		w.Write(data)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, key)
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	status, err := session.ProposePhysicalSetup(t.Context(), proposal)
	if err != nil || status.Status != "awaiting-owner" {
		t.Fatalf("candidate %v", err)
	}
	setup, err := session.ReadPhysicalSetup(t.Context(), digest)
	if err != nil || setup.ProposalSHA256 != digest {
		t.Fatalf("delivery %v", err)
	}
	wrong = true
	if _, err = session.ReadPhysicalSetup(t.Context(), digest); err == nil {
		t.Fatal("other-device result accepted")
	}
}
