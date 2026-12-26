package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadBaselineSetupExactEnrolledProof(t *testing.T) {
	device := newKey(t)
	token := tokenOfByte(9)
	hash := strings.Repeat("b", 64)
	seq := uint64(0)
	mode := "ok"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/backup-setup/read" || r.ContentLength != 0 || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("wrong setup route")
			w.WriteHeader(403)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if len(b) != 0 {
			t.Error("body supplied")
			w.WriteHeader(403)
			return
		}
		raw, e := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Intent"))
		cred, e2 := base64.RawURLEncoding.DecodeString(r.Header.Get("Wick-Chunk-Credential"))
		var i baselineSetupIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if e != nil || e2 != nil || json.Unmarshal(raw, &i) != nil || json.Unmarshal(cred, &c) != nil || i != (baselineSetupIntent{"read_baseline_setup", testWorkspace, "node", hash}) || c.NodeID != "node" || c.Token != token || c.Sequence != seq+1 {
			t.Error("wrong proof")
			w.WriteHeader(403)
			return
		}
		canonical, _ := json.Marshal(i)
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, c.Token, c.Sequence, raw)
		sum := sha256.Sum256(input)
		sig, e := base64.RawURLEncoding.DecodeString(c.Proof)
		if !bytes.Equal(canonical, raw) || e != nil || len(sig) != 64 || !ecdsa.Verify(&device.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("bad proof signature")
			w.WriteHeader(403)
			return
		}
		seq = c.Sequence
		if mode == "denied" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		result := BaselineSetup{hash, testWorkspace, "node", "{\"trust\":{}}", "{\"policy\":{}}", []byte{1}}
		if mode == "wrong" {
			result.ActorNode = "other"
		}
		if mode == "oversize" {
			fmt.Fprint(w, strings.Repeat("x", BaselineSetupLimit+1))
			return
		}
		rawResult, _ := json.Marshal(result)
		w.Write(rawResult)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, e := NewWithDeviceProof(server.URL, testWorkspace, roots, device)
	if e != nil {
		t.Fatal(e)
	}
	session := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	if _, e = session.ReadBaselineSetup(t.Context(), "bad"); e == nil || seq != 0 {
		t.Fatal("bad selector accepted")
	}
	if r, e := session.ReadBaselineSetup(t.Context(), hash); e != nil || r.EnvelopeSHA256 != hash {
		t.Fatalf("read: %v", e)
	}
	if _, e = session.ReadBaselineSetup(t.Context(), hash); e != nil || seq != 2 {
		t.Fatalf("retry: %v seq=%d", e, seq)
	}
	for _, m := range []string{"wrong", "denied", "oversize"} {
		mode = m
		if _, e = session.ReadBaselineSetup(t.Context(), hash); e == nil {
			t.Fatalf("%s accepted", m)
		}
	}
}
