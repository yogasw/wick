//go:build linux && !android

package sqlitepages

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"strings"
	"testing"
)

func TestPhysicalWireReceiptContract(t *testing.T) {
	scope := DeltaScope{Workspace: "lab", Sender: "kilo", Receiver: "kilo", Dataset: "sqlite-db", KeyID: "distinct-delta-key", KeyEpoch: 1, Generation: 2, RootReceiptSHA256: strings.Repeat("b", 64), PreviousReceiptSHA256: strings.Repeat("b", 64)}
	identity := CipherIdentity{Bytes: 3, SHA: sha256.Sum256([]byte{1, 2, 3})}
	policy := PhysicalWirePolicy{GraphID: strings.Repeat("a", 64), Epoch: 1}
	m, err := EncodePhysicalWireManifest(PendingDelta{Scope: scope, Identity: identity}, policy)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"workspace":"lab","sender":"kilo","receiver":"kilo","dataset":"sqlite-db","keyId":"distinct-delta-key","keyEpoch":1,"graphId":"` + policy.GraphID + `","rootReceiptSHA256":"` + scope.RootReceiptSHA256 + `","policyEpoch":1,"generation":2,"previousReceiptSHA256":"` + scope.PreviousReceiptSHA256 + `","cipherBytes":3,"cipherSHA256":"` + hex.EncodeToString(identity.SHA[:]) + `"}`
	if string(m) != want {
		t.Fatal("wire manifest mismatch")
	}
	wm, _ := wireManifest(scope, identity, policy)
	body, err := receiptBody(wm)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(append([]byte("wick/physical-delta-receipt/v1\x00"), body...))
	r, s, err := ecdsa.Sign(rand.Reader, key, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	receipt, _ := json.Marshal(physicalReceipt{string(body), base64.RawURLEncoding.EncodeToString(raw)})
	ctx := context.Background()
	if err := VerifyPhysicalWireReceipt(ctx, scope, identity, policy, &key.PublicKey, receipt); err != nil {
		t.Fatal(err)
	}
	bad := scope
	bad.PreviousReceiptSHA256 = strings.Repeat("c", 64)
	if VerifyPhysicalWireReceipt(ctx, bad, identity, policy, &key.PublicKey, receipt) == nil {
		t.Fatal("wrong parent accepted")
	}
	bad = scope
	bad.Generation = 3
	if VerifyPhysicalWireReceipt(ctx, bad, identity, policy, &key.PublicKey, receipt) == nil {
		t.Fatal("wrong generation accepted")
	}
	bad = scope
	bad.KeyID = "snapshot-key"
	if VerifyPhysicalWireReceipt(ctx, bad, identity, policy, &key.PublicKey, receipt) == nil {
		t.Fatal("wrong key accepted")
	}
	wrongPolicy := policy
	wrongPolicy.Epoch = 2
	if VerifyPhysicalWireReceipt(ctx, scope, identity, wrongPolicy, &key.PublicKey, receipt) == nil {
		t.Fatal("wrong epoch accepted")
	}
	identity.SHA = sha256.Sum256([]byte("bad"))
	if VerifyPhysicalWireReceipt(ctx, scope, identity, policy, &key.PublicKey, receipt) == nil {
		t.Fatal("wrong ciphertext accepted")
	}
}

// Fixture produced by createPhysicalAuthority with an ephemeral WebCrypto
// P-256 key; only the public coordinates and exact signed receipt are saved.
func TestPhysicalWireReceiptFromWorker(t *testing.T) {
	raw, err := os.ReadFile("testdata/physical-wire-receipt-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Manifest, Receipt, PublicX, PublicY string }
	if json.Unmarshal(raw, &f) != nil {
		t.Fatal("bad fixture")
	}
	x, err := base64.RawURLEncoding.DecodeString(f.PublicX)
	if err != nil {
		t.Fatal(err)
	}
	y, err := base64.RawURLEncoding.DecodeString(f.PublicY)
	if err != nil {
		t.Fatal(err)
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	scope := DeltaScope{Workspace: "lab", Sender: "kilo", Receiver: "kilo", Dataset: "sqlite-db", KeyID: "distinct-delta-key", KeyEpoch: 1, Generation: 2, RootReceiptSHA256: strings.Repeat("b", 64), PreviousReceiptSHA256: strings.Repeat("b", 64)}
	identity := CipherIdentity{Bytes: 3, SHA: sha256.Sum256([]byte{1, 2, 3})}
	policy := PhysicalWirePolicy{GraphID: strings.Repeat("a", 64), Epoch: 1}
	m, err := EncodePhysicalWireManifest(PendingDelta{Scope: scope, Identity: identity}, policy)
	if err != nil || string(m) != f.Manifest {
		t.Fatal("manifest differs from actual Worker")
	}
	if err := VerifyPhysicalWireReceipt(context.Background(), scope, identity, policy, pub, []byte(f.Receipt)); err != nil {
		t.Fatal(err)
	}
}
