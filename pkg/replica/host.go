package replica

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// ConfiguredTrustFile selects the operator's host-provisioned trust manifest.
// An invalid nonempty override disables selection instead of falling back to
// unrelated legacy trust. This only selects a path; readers verify custody.
func ConfiguredTrustFile(home string) string {
	path := os.Getenv("WICK_REPLICA_TRUST_FILE")
	if path == "" {
		return DefaultTrustFile(home)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return ""
	}
	return path
}

// DefaultTrustFile locates the existing host/service trust manifest for this
// home. This is only a path convention, not proof the file exists or is trusted.
func DefaultTrustFile(home string) string {
	if !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".config", "wick-control-plane", "replica-trust.json")
}

// CaptureRequest identifies an owner-mapped stable logical record only. The
// core resolves local identity, owner, kind and current policy. No DB path,
// SQL, local credentials, or arbitrary setting keys are accepted from plugin.
type CaptureRequest struct {
	Key Key `json:"key"`
}
type CaptureResult struct {
	Key      Key      `json:"key"`
	Metadata Metadata `json:"metadata"`
	Status   string   `json:"status,omitempty"`
}

// ApplyRequest contains only the exact authority-signed delivery and its
// opaque ciphertext. The core must verify the receipt, current recipient
// permission, durable local mapping, causal eligibility, and decrypt itself.
// Expected local values/UUIDs/owners MUST come from the trusted core resolver.
type ApplyRequest struct {
	Delivery LogicalDelivery `json:"delivery"`
	Content  []byte          `json:"content"`
	Envelope []byte          `json:"envelope"`
	// Optional only for the local-only development trust profile. Remote
	// provisioned trust requires an independent signed current-head assertion.
	RemotePermit json.RawMessage `json:"remotePermit,omitempty"`
}
type ApplyResult struct {
	RevisionID string `json:"revisionId"`
	Status     string `json:"status"`
}

// ConnectorCatalog contains only public opaque record IDs; no local metadata.
type ConnectorCatalog struct {
	Workspace string `json:"workspace"`
	Graph     string `json:"graph"`
	Node      string `json:"node"`
	Epoch     uint64 `json:"epoch"`
	Keys      []Key  `json:"keys"`
}
type ConnectorDraftRequest struct {
	Catalog ConnectorCatalog `json:"catalog"`
	Union   []Key            `json:"union"`
}

// SealSettingsRequest supplies only a signed current cohort and proposed
// causal revision. Core reads and encrypts the actual approved field values.
type SealSettingsRequest struct {
	Draft  Revision     `json:"draft"`
	Cohort SignedCohort `json:"cohort"`
}
type SealSettingsResult struct {
	Status      string           `json:"status"`
	Publication *OutgoingLogical `json:"publication,omitempty"`
}
