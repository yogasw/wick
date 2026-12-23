package replica

// MappingCommitmentClaims are the only CAS information that may cross the
// Gate transport. The local grant signer is enrolled independently; the
// provider must not accept ordinary plugin-supplied digests.
const MappingAttestationDomain = "wick/replica-mapping-attestation/v1\x00"

type MappingCommitmentClaims struct {
	Workspace            string `json:"workspace"`
	Graph                string `json:"graph"`
	Node                 string `json:"node"`
	RecipientFingerprint string `json:"recipientFingerprint"`
	Epoch                uint64 `json:"epoch"`
	Key                  Key    `json:"key"`
	SourceNode           string `json:"sourceNode"`
	RevisionID           string `json:"revisionId"`
	ReceiptSHA256        string `json:"receiptSHA256"`
	MappingDigest        string `json:"mappingDigest"`
	IssuedAt             int64  `json:"issuedAt"`
	ExpiresAt            int64  `json:"expiresAt"`
}
type MappingAttestation struct {
	Claims    MappingCommitmentClaims `json:"claims"`
	Signature string                  `json:"signature"`
}
