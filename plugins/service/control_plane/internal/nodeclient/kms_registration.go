package nodeclient

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
)

// KMSRegistrationCandidate returns only the exact owner-visible scope and expiry.
type KMSRegistrationCandidate struct {
	Proposal  pqwrap.RegistrationProposal `json:"proposal"`
	ExpiresAt int64                       `json:"expiresAt"`
}

// StageKMSRegistration forwards only ciphertext from the protected native
// preparation package, using a fresh enrolled proof. This cannot approve it.
func (s *Session) StageKMSRegistration(ctx context.Context, pkg pqwrap.RegistrationPackage) (KMSRegistrationCandidate, error) {
	var candidate KMSRegistrationCandidate
	if s == nil || s.client == nil || pkg.Validate() != nil {
		return candidate, errDeviceProof
	}
	p := pkg.Intent.Proposal
	fp, err := base64.RawURLEncoding.Strict().DecodeString(s.fingerprint)
	if err != nil || len(fp) != 32 || p.Recipient != hex.EncodeToString(fp) ||
		p.Workspace != s.client.workspace || p.Node != s.nodeID {
		return candidate, errDeviceProof
	}
	body, err := json.Marshal(pkg.EncryptedBundles)
	if err != nil || len(body) > 4096 {
		return candidate, errDeviceProof
	}
	raw, err := s.kmsRequest(ctx, "register", pkg.Intent, "", "", body)
	if err != nil {
		return candidate, err
	}
	if err = json.Unmarshal(raw, &candidate); err != nil ||
		!reflect.DeepEqual(candidate.Proposal, p) ||
		candidate.ExpiresAt <= time.Now().UnixMilli() ||
		candidate.ExpiresAt > time.Now().Add(15*time.Minute+5*time.Second).UnixMilli() {
		return KMSRegistrationCandidate{}, errors.New("workspace KMS candidate was not confirmed")
	}
	return candidate, nil
}
