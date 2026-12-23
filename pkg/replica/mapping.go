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

// MappingOwnerApproval is public: it commits to private local mappings
// and binds all three pinned authorities to one enrolled device.
type MappingOwnerApproval struct {
	Workspace           string `json:"workspace"`
	Graph               string `json:"graph"`
	Node                string `json:"node"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	Epoch               uint64 `json:"epoch"`
	PolicySHA256        string `json:"policySHA256"`
	GrantFingerprint    string `json:"grantFingerprint"`
	ReceiptFingerprint  string `json:"receiptFingerprint"`
	RemoteFingerprint   string `json:"remoteFingerprint"`
	RecordKeys          []Key  `json:"recordKeys"`
}
type MappingOwnerProposal struct {
	Approval       MappingOwnerApproval `json:"approval"`
	GrantPublicDER string               `json:"grantPublicDER"`
	RecoveryPublic string               `json:"recoveryPublic"`
}
type SignedMappingApproval struct {
	Approval       MappingOwnerApproval `json:"approval"`
	Signature      string               `json:"signature"`
	GrantPublicDER string               `json:"grantPublicDER"`
	RecoveryPublic string               `json:"recoveryPublic"`
}
