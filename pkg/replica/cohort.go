package replica

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"time"
)

const CohortDomain = "wick/logical-cohort/v1\x00"

type CohortMember struct {
	Node                string `json:"node"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	GrantEpoch          uint64 `json:"grantEpoch"`
	RecoveryPublic      string `json:"recoveryPublic"`
	PolicySHA256        string `json:"policySHA256"`
}
type CohortClaims struct {
	Workspace string         `json:"workspace"`
	Graph     string         `json:"graph"`
	Node      string         `json:"node"`
	Epoch     uint64         `json:"epoch"`
	Records   []Key          `json:"records"`
	Members   []CohortMember `json:"members"`
	IssuedAt  int64          `json:"issuedAt"`
	ExpiresAt int64          `json:"expiresAt"`
}
type SignedCohort struct {
	Claims    CohortClaims `json:"claims"`
	Signature string       `json:"signature"`
}

// VerifyCohort checks a short-lived exact two-device scope against the local
// owner-approved proposal and pre-pinned remote issuer. The signed cohort
// never relaxes per-delivery/record current Gate authorization. Epoch 2 is
// only the reviewed first successor: it must still match the independently
// owner-approved local proposal and every signed cohort member and record.
func VerifyCohort(v SignedCohort, p MappingOwnerProposal, pin *ecdsa.PublicKey, now time.Time) ([]RecipientPublic, error) {
	c := v.Claims
	a := p.Approval
	n := now.UnixMilli()
	if pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil ||
		!pin.Curve.IsOnCurve(pin.X, pin.Y) ||
		c.Workspace != a.Workspace || c.Graph != a.Graph || c.Node != a.Node ||
		c.Epoch != a.Epoch || (c.Epoch != 1 && c.Epoch != 2) ||
		c.IssuedAt <= 0 || c.IssuedAt > n || c.ExpiresAt <= n || c.ExpiresAt-c.IssuedAt > 120000 ||
		len(c.Records) != len(a.RecordKeys) || len(c.Records) < 1 || len(c.Records) > 1024 ||
		len(c.Members) != 2 || c.Members[0].Node >= c.Members[1].Node {
		return nil, ErrInvalid
	}
	seen := map[Key]bool{}
	for _, k := range a.RecordKeys {
		if !LogicalMetadataKey(k) || seen[k] {
			return nil, ErrInvalid
		}
		seen[k] = true
	}
	for i, k := range c.Records {
		if !seen[k] || (i > 0 && (c.Records[i-1].Dataset > k.Dataset || c.Records[i-1].Dataset == k.Dataset && c.Records[i-1].ID >= k.ID)) {
			return nil, ErrInvalid
		}
		delete(seen, k)
	}
	der, e := x509.MarshalPKIXPublicKey(pin)
	if e != nil || Fingerprint(der) != a.RemoteFingerprint {
		return nil, ErrInvalid
	}
	raw, e := base64.RawURLEncoding.Strict().DecodeString(v.Signature)
	if e != nil || len(raw) != 64 || base64.RawURLEncoding.EncodeToString(raw) != v.Signature {
		return nil, ErrInvalid
	}
	body, e := json.Marshal(c)
	if e != nil {
		return nil, ErrInvalid
	}
	sum := sha256.Sum256(append([]byte(CohortDomain), body...))
	if !ecdsa.Verify(pin, sum[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:])) {
		return nil, ErrInvalid
	}
	out := make([]RecipientPublic, 0, 2)
	self := false
	for _, m := range c.Members {
		if !ValidID(m.Node) || !Digest(m.RecoveryFingerprint) || !Digest(m.PolicySHA256) || m.GrantEpoch != c.Epoch || len(m.RecoveryPublic) != 1622 {
			return nil, ErrInvalid
		}
		key, e := base64.RawURLEncoding.Strict().DecodeString(m.RecoveryPublic)
		if e != nil || len(key) != 1216 || base64.RawURLEncoding.EncodeToString(key) != m.RecoveryPublic || Fingerprint(key) != m.RecoveryFingerprint {
			return nil, ErrInvalid
		}
		if _, e = hpke.MLKEM768X25519().NewPublicKey(key); e != nil {
			return nil, ErrInvalid
		}
		if m.Node == a.Node {
			if m.PolicySHA256 != a.PolicySHA256 || m.RecoveryFingerprint != a.RecoveryFingerprint || m.RecoveryPublic != p.RecoveryPublic {
				return nil, ErrInvalid
			}
			self = true
		}
		out = append(out, RecipientPublic{Grant: Recipient{Node: m.Node, RecoveryFingerprint: m.RecoveryFingerprint, GrantEpoch: m.GrantEpoch}, Public: key})
	}
	if !self || out[0].Grant.RecoveryFingerprint == out[1].Grant.RecoveryFingerprint {
		return nil, ErrInvalid
	}
	return out, nil
}

// VerifyMappingApproval checks the exact public approval against the local
// proposal and pinned owner key. This is deliberately usable in the native
// service without importing the private core policy or local CAS values.
func VerifyMappingApproval(a SignedMappingApproval, p MappingOwnerProposal, pin *ecdsa.PublicKey) error {
	if pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil || !pin.Curve.IsOnCurve(pin.X, pin.Y) || a.GrantPublicDER != p.GrantPublicDER || a.RecoveryPublic != p.RecoveryPublic {
		return ErrInvalid
	}
	want, e := json.Marshal(p.Approval)
	if e != nil {
		return ErrInvalid
	}
	have, e := json.Marshal(a.Approval)
	if e != nil || string(want) != string(have) {
		return ErrInvalid
	}
	sig, e := base64.RawURLEncoding.Strict().DecodeString(a.Signature)
	if e != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != a.Signature {
		return ErrInvalid
	}
	h := sha256.Sum256(append([]byte("wick/replica-owner-policy/v1\x00"), have...))
	if !ecdsa.Verify(pin, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return ErrInvalid
	}
	return nil
}
