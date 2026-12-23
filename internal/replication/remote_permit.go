package replication

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"

	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/replica"
)

// RemoteApplyPermit is issued by the private causal authority only after
// checking the singleton committed head and current enrolled cohort. It owns
// no local plaintext mapping state. Local grant + receipt + remote authority
// all have distinct pins; a remote proof cannot authorize a local CAS alone.
type RemoteApplyPermit struct {
	Action               string      `json:"action"`
	Workspace            string      `json:"workspace"`
	Graph                string      `json:"graph"`
	Node                 string      `json:"node"`
	RecipientFingerprint string      `json:"recipientFingerprint"`
	Epoch                uint64      `json:"epoch"`
	Key                  replica.Key `json:"key"`
	SourceNode           string      `json:"sourceNode"`
	RevisionID           string      `json:"revisionId"`
	ReceiptSHA256        string      `json:"receiptSHA256"`
	MappingDigest        string      `json:"mappingDigest"`
	IssuedAt             int64       `json:"issuedAt"`
	ExpiresAt            int64       `json:"expiresAt"`
}
type SignedRemoteApplyPermit struct {
	Permit    RemoteApplyPermit `json:"permit"`
	Signature string            `json:"signature"`
}

const remoteApplyDomain = "wick/remote-replica-apply/v1\x00"
const expectationDomain = "wick/local-replica-expectation/v1\x00"

// MappingCommitment binds the exact private local mapping/CAS state, not a
// plugin-selected plaintext value. The independently approved mapping
// authority may store the commitment but never raw local state in Gate/R2.
func MappingCommitment(p LocalPermit) string {
	v := struct {
		Local                  connectors.JoinConnectorIdentity `json:"local"`
		ExpectedLabel          *string                          `json:"expectedLabel"`
		PreviousRevision       string                           `json:"previousRevision"`
		ExpectedUI             bool                             `json:"expectedUI"`
		ExpectedSettingsDigest string                           `json:"expectedSettingsDigest,omitempty"`
	}{p.Local, p.ExpectedLabel, p.PreviousRevision, p.ExpectedUI, p.ExpectedSettingsDigest}
	raw, _ := json.Marshal(v)
	h := sha256.Sum256(append([]byte(expectationDomain), raw...))
	return hex.EncodeToString(h[:])
}
func samePin(a, b *ecdsa.PublicKey) bool {
	return validPin(a) && validPin(b) && a.X.Cmp(b.X) == 0 && a.Y.Cmp(b.Y) == 0
}
func (r *ProvisionedResolver) verifyRemoteApply(raw []byte, p LocalPermit) error {
	// The explicit local-only profile remains available for synthetic tests
	// and offline development. Any remote input without a pinned authority
	// is rejected; a remote-provisioned profile must always supply proof.
	if r.Trust.RemotePin == nil {
		if len(raw) == 0 {
			return nil
		}
		return ErrDenied
	}
	pin := r.Trust.RemotePin
	if !validPin(pin) || samePin(pin, r.Trust.GrantPin) || samePin(pin, r.Trust.ReceiptPin) || len(raw) < 1 || len(raw) > 8192 {
		return ErrDenied
	}
	var v SignedRemoteApplyPermit
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil {
		return ErrDenied
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return ErrDenied
	}
	canonical, err := json.Marshal(v)
	if err != nil || !bytes.Equal(canonical, raw) {
		return ErrDenied
	}
	q := v.Permit
	now := r.now().UnixMilli()
	if q.Action != "apply" || q.Workspace != p.Workspace || q.Graph != p.Graph || q.Node != p.Node || q.RecipientFingerprint != p.RecipientFingerprint || q.Epoch != p.Epoch || q.Key != p.Key || q.SourceNode != p.SourceNode || q.RevisionID != p.RevisionID || q.ReceiptSHA256 != p.ReceiptSHA256 || q.MappingDigest != MappingCommitment(p) || q.IssuedAt <= 0 || q.IssuedAt > now || q.ExpiresAt <= now || q.ExpiresAt-q.IssuedAt > 30_000 {
		return ErrDenied
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(v.Signature)
	if err != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != v.Signature {
		return ErrDenied
	}
	body, err := json.Marshal(q)
	if err != nil {
		return ErrDenied
	}
	h := sha256.Sum256(append([]byte(remoteApplyDomain), body...))
	if !ecdsa.Verify(pin, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return ErrDenied
	}
	return nil
}
