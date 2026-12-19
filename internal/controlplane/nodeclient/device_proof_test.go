package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestProofBindsRawRequestAndProtectedResume(t *testing.T) {
	key, wrong := newKey(t), newKey(t)
	fp, err := Fingerprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	node := Node{ID: "device-1", Label: "Fixture", Platform: "linux", Fingerprint: fp, CreatedAt: 1000}
	const version = "local <测试>"
	ticket, bearer := tokenOfByte(4), tokenOfByte(5)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/v1/enroll" {
			jsonReply(w, 201, enrollmentResponse{Node: node, Token: bearer, Workspace: testWorkspace})
			return
		}
		headers := r.Header
		seq := headers.Get("X-Wick-Sequence")
		raw, err := io.ReadAll(r.Body)
		sig, err2 := base64.RawURLEncoding.Strict().DecodeString(headers.Get("X-Wick-Device-Proof"))
		tokenHash, bodyHash := sha256.Sum256([]byte(bearer)), sha256.Sum256(raw)
		encoded := base64.RawURLEncoding.EncodeToString
		signed := fmt.Sprintf(`["wick-control-plane:node-request:v1",%q,"device-1","POST","/v1/nodes/device-1/heartbeat",%q,%q,%q]`,
			testWorkspace, seq, encoded(tokenHash[:]), encoded(bodyHash[:]))
		sum := sha256.Sum256([]byte(signed))
		if err != nil || err2 != nil || len(sig) != 64 || r.Method != "POST" ||
			headers.Get("Authorization") != "Bearer "+bearer ||
			seq != strconv.Itoa(int(requests.Load())-1) ||
			!ecdsa.Verify(&key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("invalid device request proof")
			w.WriteHeader(401)
			return
		}
		updated := node
		now := int64(2000)
		v := version
		updated.LastSeen, updated.Version = &now, &v
		jsonReply(w, 200, map[string]Node{"node": updated})
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	c, err := NewWithDeviceProof(server.URL, testWorkspace, roots, key)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	seq := new(fakeSequence)
	if _, _, err := c.Enroll(ctx, ticket, "linux", wrong, seq); err == nil || requests.Load() != 0 {
		t.Fatal("proof client enrolled a different signer")
	}
	s, _, err := c.EnrollWithDeviceProof(ctx, ticket, "linux", seq)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Heartbeat(ctx, version); err != nil {
		t.Fatal(err)
	}
	sealKey := bytes.Repeat([]byte{6}, 32)
	sealed, err := s.SealSession(sealKey)
	if err != nil {
		t.Fatal(err)
	}
	identity := SessionIdentity{NodeID: node.ID, Platform: "linux", Device: &key.PublicKey}
	legacy, err := NewLegacyStaging(server.URL, testWorkspace, roots)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ResumeSession(sealKey, sealed, identity, seq); err == nil {
		t.Fatal("proof-mode envelope accepted by bearer-only client")
	}
	resumed, err := c.ResumeSession(sealKey, sealed, identity, seq)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resumed.Heartbeat(ctx, version); err != nil {
		t.Fatal(err)
	}
}

func TestClientDefaultsRequireDeviceSigner(t *testing.T) {
	const endpoint = "https://management.invalid"
	if c, err := New(endpoint, testWorkspace, nil, nil); c != nil || err == nil {
		t.Fatal("default constructor fell back without a signing key")
	}
	key := newKey(t)
	c, err := New(endpoint, testWorkspace, nil, key)
	if err != nil || c.device == nil {
		t.Fatal("default constructor did not install proof signer")
	}
	legacy, err := NewLegacyStaging(endpoint, testWorkspace, nil)
	if err != nil || legacy.device != nil {
		t.Fatal("explicit legacy fixture constructor not available")
	}
}
