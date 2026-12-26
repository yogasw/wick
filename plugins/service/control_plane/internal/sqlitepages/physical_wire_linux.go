//go:build linux && !android

package sqlitepages

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
)

// PhysicalWirePolicy is the independently verified graph and owner-policy
// epoch. Its resolver must confirm the currently authorized delta key,
// actual source receipt and enrolled devices; this type is not approval.
type PhysicalWirePolicy struct {
	GraphID string
	Epoch   uint64
}

const maxPhysicalWireCipher = 8 << 20
const PhysicalGenerationLimit = 4096

// physicalManifest matches the exact field ordering of the private TS
// authority. It exposes no plaintext DB hash or page content.
type physicalManifest struct {
	Workspace             string `json:"workspace"`
	Sender                string `json:"sender"`
	Receiver              string `json:"receiver"`
	Dataset               string `json:"dataset"`
	KeyID                 string `json:"keyId"`
	KeyEpoch              uint32 `json:"keyEpoch"`
	GraphID               string `json:"graphId"`
	RootReceiptSHA256     string `json:"rootReceiptSHA256"`
	PolicyEpoch           uint64 `json:"policyEpoch"`
	Generation            uint64 `json:"generation"`
	PreviousReceiptSHA256 string `json:"previousReceiptSHA256"`
	CipherBytes           int64  `json:"cipherBytes"`
	CipherSHA256          string `json:"cipherSHA256"`
}

func wireManifest(scope DeltaScope, identity CipherIdentity, p PhysicalWirePolicy) (physicalManifest, error) {
	if _, err := scopeBytes(scope); err != nil || scope.Generation < 2 || scope.Generation > PhysicalGenerationLimit || !digestHex.MatchString(p.GraphID) || p.Epoch < 1 || p.Epoch > (1<<53)-1 || identity.Bytes < 1 || identity.Bytes > maxPhysicalWireCipher || identity.SHA == ([32]byte{}) {
		return physicalManifest{}, ErrSealedDelta
	}
	return physicalManifest{scope.Workspace, scope.Sender, scope.Receiver, scope.Dataset, scope.KeyID, scope.KeyEpoch, p.GraphID, scope.RootReceiptSHA256, p.Epoch, scope.Generation, scope.PreviousReceiptSHA256, identity.Bytes, hex.EncodeToString(identity.SHA[:])}, nil
}
func EncodePhysicalWireManifest(pending PendingDelta, policy PhysicalWirePolicy) ([]byte, error) {
	m, err := wireManifest(pending.Scope, pending.Identity, policy)
	if err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

type physicalReceipt struct {
	Body      string `json:"body"`
	Signature string `json:"signature"`
}

func receiptBody(m physicalManifest) ([]byte, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return json.Marshal([]any{"wick-physical-delta-receipt-v1", hex.EncodeToString(sum[:]), m.Workspace, m.Sender, m.Receiver, m.Dataset, m.KeyID, m.KeyEpoch, m.GraphID, m.PolicyEpoch, m.RootReceiptSHA256, m.PreviousReceiptSHA256, m.Generation, m.CipherBytes, m.CipherSHA256})
}

// VerifyPhysicalWireReceipt verifies exact canonical signed ciphertext claims
// against a pinned P-256 authority key. Use only for delta generations >=2;
// the original generation-1 baseline receipt has its own verification path.
// The sealed manifest and receiver replay independently verify target bytes.
// The caller must separately check live authorization against policy/graph.
func VerifyPhysicalWireReceipt(ctx context.Context, scope DeltaScope, identity CipherIdentity, p PhysicalWirePolicy, pub *ecdsa.PublicKey, receipt []byte) error {
	if ctx.Err() != nil || pub == nil || pub.Curve != elliptic.P256() || pub.X == nil || pub.Y == nil || !pub.Curve.IsOnCurve(pub.X, pub.Y) || len(receipt) == 0 || len(receipt) > 8192 {
		return ErrSealedDelta
	}
	m, err := wireManifest(scope, identity, p)
	if err != nil {
		return err
	}
	expected, err := receiptBody(m)
	if err != nil {
		return err
	}
	var r physicalReceipt
	if json.Unmarshal(receipt, &r) != nil || !bytes.Equal([]byte(r.Body), expected) {
		return ErrSealedDelta
	}
	canonical, err := json.Marshal(r)
	if err != nil || !bytes.Equal(receipt, canonical) {
		return ErrSealedDelta
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(r.Signature)
	if err != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != r.Signature {
		return ErrSealedDelta
	}
	msg := sha256.Sum256(append([]byte("wick/physical-delta-receipt/v1\x00"), expected...))
	if !ecdsa.Verify(pub, msg[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return ErrSealedDelta
	}
	return nil
}

// DecodePhysicalWireManifest checks exact canonical wire bytes and pinned
// graph/policy. The caller must separately verify the signature and chain.
func DecodePhysicalWireManifest(raw []byte, p PhysicalWirePolicy) (DeltaScope, CipherIdentity, error) {
	if len(raw) == 0 || len(raw) > 4096 {
		return DeltaScope{}, CipherIdentity{}, ErrSealedDelta
	}
	var m physicalManifest
	if json.Unmarshal(raw, &m) != nil || m.GraphID != p.GraphID || m.PolicyEpoch != p.Epoch {
		return DeltaScope{}, CipherIdentity{}, ErrSealedDelta
	}
	s := DeltaScope{Workspace: m.Workspace, Sender: m.Sender, Receiver: m.Receiver, Dataset: m.Dataset, KeyID: m.KeyID, KeyEpoch: m.KeyEpoch, RootReceiptSHA256: m.RootReceiptSHA256, PreviousReceiptSHA256: m.PreviousReceiptSHA256, Generation: m.Generation}
	var identity CipherIdentity
	identity.Bytes = m.CipherBytes
	h, err := hex.DecodeString(m.CipherSHA256)
	if err != nil || len(h) != 32 {
		return DeltaScope{}, CipherIdentity{}, ErrSealedDelta
	}
	copy(identity.SHA[:], h)
	canonical, err := wireManifest(s, identity, p)
	if err != nil {
		return DeltaScope{}, CipherIdentity{}, err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil || !bytes.Equal(raw, encoded) {
		return DeltaScope{}, CipherIdentity{}, ErrSealedDelta
	}
	return s, identity, nil
}
