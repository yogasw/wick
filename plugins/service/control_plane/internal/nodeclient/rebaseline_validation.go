package nodeclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"math/big"
	"time"
)

const rebaselineValidationAudience = "wick-control-plane-rebaseline-validation-v1"
const rebaselineValidationDomain = "wick/control-plane-rebaseline-validation/v1\x00"
const rebaselineDetachedAudience = "wick-control-plane-rebaseline-detached-v1"
const rebaselineDetachedDomain = "wick/control-plane-rebaseline-detached/v1\x00"

var errRebaselineValidation = errors.New("detached rebaseline validation unavailable")

type RebaselineValidator struct {
	NodeID              string `json:"nodeId"`
	ProofFingerprint    string `json:"proofFingerprint"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	Mode                string `json:"mode"`
}

type RebaselineValidationBody struct {
	Version                 uint64              `json:"version"`
	Audience                string              `json:"audience"`
	OperationID             string              `json:"operationId"`
	ProposalSHA256          string              `json:"proposalSHA256"`
	Workspace               string              `json:"workspace"`
	SourceNode              string              `json:"sourceNode"`
	Validator               RebaselineValidator `json:"validator"`
	GraphID                 string              `json:"graphId"`
	ManifestSHA256          string              `json:"manifestSHA256"`
	ReceiptSHA256           string              `json:"receiptSHA256"`
	SnapshotID              string              `json:"snapshotId"`
	KeyID                   string              `json:"keyId"`
	KeyEpoch                uint32              `json:"keyEpoch"`
	PolicyEpoch             uint64              `json:"policyEpoch"`
	Generation              uint64              `json:"generation"`
	SchemaSHA256            string              `json:"schemaSHA256"`
	RecipientEnvelopeSHA256 string              `json:"recipientEnvelopeSHA256"`
	ExpiresAt               int64               `json:"expiresAt"`
}
type SignedRebaselineValidationPermit struct {
	Body      RebaselineValidationBody `json:"body"`
	Signature string                   `json:"signature"`
}
type VerifiedRebaselineValidationPermit struct {
	permit SignedRebaselineValidationPermit
}

func (v VerifiedRebaselineValidationPermit) Body() RebaselineValidationBody { return v.permit.Body }
func (v VerifiedRebaselineValidationPermit) Digest() string {
	raw, err := json.Marshal(v.permit)
	if err != nil || v.permit.Signature == "" {
		return ""
	}
	return joinDigest(raw)
}
func (v VerifiedRebaselineValidationPermit) ValidAt(now time.Time) bool {
	return v.permit.Signature != "" && now.Unix() < v.permit.Body.ExpiresAt
}

// Decode only the exact canonical signed wrapper, rejecting unknown fields,
// alternate field order or trailing bytes before any authority operation.
func DecodeRebaselineValidationPermit(raw []byte) (SignedRebaselineValidationPermit, error) {
	var v SignedRebaselineValidationPermit
	if len(raw) == 0 || len(raw) > 8192 || json.Unmarshal(raw, &v) != nil {
		return v, fmt.Errorf("%w: permit_decode", errRebaselineValidation)
	}
	canonical, e := json.Marshal(v)
	if e != nil || !bytes.Equal(canonical, raw) {
		return SignedRebaselineValidationPermit{}, fmt.Errorf("%w: permit_not_canonical", errRebaselineValidation)
	}
	return v, nil
}

// Validator modes mirror sync/rebaseline-same-node.ts. Same node is allowed
// only with the explicit same-node mode (owner opt-in, auto + same-node-local).
const (
	DetachedValidatorMode = "detached-r2-restore-v1"
	SameNodeValidatorMode = "same-node-r2-restore-v1"
)

// ValidatorModeMatches requires: distinct nodes ⇔ detached mode, same node ⇔ same-node mode.
func ValidatorModeMatches(mode, source, validator string) bool {
	return (mode == DetachedValidatorMode && source != validator) || (mode == SameNodeValidatorMode && source == validator)
}

func VerifyRebaselineValidationPermit(p SignedRebaselineValidationPermit, pin *ecdsa.PublicKey, workspace, graph, node, proof, recovery string, now time.Time) (VerifiedRebaselineValidationPermit, error) {
	b := p.Body
	if r := rebaselinePermitMismatch(b, pin, workspace, graph, node, proof, recovery, now); r != "" {
		return VerifiedRebaselineValidationPermit{}, fmt.Errorf("%w: %s", errRebaselineValidation, r)
	}
	if pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil || !pin.Curve.IsOnCurve(pin.X, pin.Y) ||
		b.Version != 1 || b.Audience != rebaselineValidationAudience || b.Workspace != workspace || b.GraphID != graph || b.Validator.NodeID != node ||
		b.Validator.ProofFingerprint != proof || b.Validator.RecoveryFingerprint != recovery ||
		!ValidatorModeMatches(b.Validator.Mode, b.SourceNode, node) || !idPattern.MatchString(b.Workspace) || !idPattern.MatchString(b.SourceNode) || !idPattern.MatchString(node) || !validToken(proof) ||
		b.SnapshotID != "rb-"+b.OperationID || b.KeyID != "rb-data-"+b.OperationID || b.Generation != 1 || b.KeyEpoch == 0 || b.PolicyEpoch == 0 || b.PolicyEpoch > 1<<53-1 ||
		b.ExpiresAt <= now.Unix() || b.ExpiresAt > now.Add(time.Duration(snapshotstream.StagedBaselineWindowMaxSeconds)*time.Second).Unix() {
		return VerifiedRebaselineValidationPermit{}, errRebaselineValidation
	}
	for _, h := range []string{b.OperationID, b.ProposalSHA256, b.GraphID, b.ManifestSHA256, b.ReceiptSHA256, b.SchemaSHA256, b.RecipientEnvelopeSHA256, recovery} {
		if !joinHash.MatchString(h) {
			return VerifiedRebaselineValidationPermit{}, errRebaselineValidation
		}
	}
	raw, e := json.Marshal(b)
	if e != nil {
		return VerifiedRebaselineValidationPermit{}, errRebaselineValidation
	}
	sig, e := base64.RawURLEncoding.Strict().DecodeString(p.Signature)
	if e != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != p.Signature {
		return VerifiedRebaselineValidationPermit{}, errRebaselineValidation
	}
	sum := sha256.Sum256(append([]byte(rebaselineValidationDomain), raw...))
	if !ecdsa.Verify(pin, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return VerifiedRebaselineValidationPermit{}, errRebaselineValidation
	}
	return VerifiedRebaselineValidationPermit{permit: p}, nil
}

type RebaselineDetachedBody struct {
	Version                   uint64 `json:"version"`
	Audience                  string `json:"audience"`
	OperationID               string `json:"operationId"`
	ProposalSHA256            string `json:"proposalSHA256"`
	PermitSHA256              string `json:"permitSHA256"`
	Workspace                 string `json:"workspace"`
	SourceNode                string `json:"sourceNode"`
	ValidatorNode             string `json:"validatorNode"`
	ValidatorProofFingerprint string `json:"validatorProofFingerprint"`
	GraphID                   string `json:"graphId"`
	ManifestSHA256            string `json:"manifestSHA256"`
	ReceiptSHA256             string `json:"receiptSHA256"`
	SchemaSHA256              string `json:"schemaSHA256"`
	Integrity                 string `json:"integrity"`
	ForeignKeys               string `json:"foreignKeys"`
	ScratchCleaned            bool   `json:"scratchCleaned"`
	LiveInstall               bool   `json:"liveInstall"`
	VerifiedAt                int64  `json:"verifiedAt"`
}
type SignedRebaselineDetachedValidation struct {
	Body      RebaselineDetachedBody `json:"body"`
	Signature string                 `json:"signature"`
}

// SignRebaselineDetachedValidation is narrowly scoped to the exact verified
// permit and this enrolled validator session. The caller's detached SQLite
// validation and checked scratch cleanup must both have succeeded first.
// No caller-controlled body, arbitrary signing domain or source signer.
func (s *Session) MatchesRebaselineValidator(v VerifiedRebaselineValidationPermit, now time.Time) bool {
	b := v.Body()
	return s != nil && s.client != nil && s.client.device != nil && v.ValidAt(now) && b.Workspace == s.client.workspace &&
		s.nodeID == b.Validator.NodeID && ValidatorModeMatches(b.Validator.Mode, b.SourceNode, s.nodeID) && s.fingerprint == b.Validator.ProofFingerprint &&
		s.client.device.fingerprint == s.fingerprint && joinHash.MatchString(v.Digest())
}
func (s *Session) SignRebaselineDetachedValidation(v VerifiedRebaselineValidationPermit, now time.Time) (SignedRebaselineDetachedValidation, error) {
	if !s.MatchesRebaselineValidator(v, now) {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	body := rebaselineDetachedBody(v, now.Unix())
	raw, e := json.Marshal(body)
	if e != nil {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	sig, e := s.client.device.signDeviceInput(append([]byte(rebaselineDetachedDomain), raw...))
	if e != nil {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	return SignedRebaselineDetachedValidation{Body: body, Signature: sig}, nil
}

func rebaselineDetachedBody(v VerifiedRebaselineValidationPermit, verifiedAt int64) RebaselineDetachedBody {
	b := v.Body()
	return RebaselineDetachedBody{Version: 1, Audience: rebaselineDetachedAudience, OperationID: b.OperationID, ProposalSHA256: b.ProposalSHA256, PermitSHA256: v.Digest(),
		Workspace: b.Workspace, SourceNode: b.SourceNode, ValidatorNode: b.Validator.NodeID, ValidatorProofFingerprint: b.Validator.ProofFingerprint, GraphID: b.GraphID,
		ManifestSHA256: b.ManifestSHA256, ReceiptSHA256: b.ReceiptSHA256, SchemaSHA256: b.SchemaSHA256, Integrity: "ok", ForeignKeys: "ok", ScratchCleaned: true, LiveInstall: false, VerifiedAt: verifiedAt}
}

// VerifyRetainedRebaselineDetachedValidation recovers only the exact prior
// locally signed proof for retry. The caller must freshly reauthorize the
// durable staged grant before returning/reporting it.
func (s *Session) VerifyRetainedRebaselineDetachedValidation(v VerifiedRebaselineValidationPermit, raw []byte, now time.Time) (SignedRebaselineDetachedValidation, error) {
	var r SignedRebaselineDetachedValidation
	if !s.MatchesRebaselineValidator(v, now) || len(raw) == 0 || len(raw) > 4096 || json.Unmarshal(raw, &r) != nil ||
		r.Body.VerifiedAt <= 0 || r.Body.VerifiedAt > now.Unix() || r.Body.VerifiedAt >= v.Body().ExpiresAt ||
		r.Body != rebaselineDetachedBody(v, r.Body.VerifiedAt) {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	canonical, e := json.Marshal(r)
	if e != nil || !bytes.Equal(raw, canonical) {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	body, e := json.Marshal(r.Body)
	if e != nil {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	sig, e := base64.RawURLEncoding.Strict().DecodeString(r.Signature)
	if e != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != r.Signature {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	pub, ok := s.client.device.key.Public().(*ecdsa.PublicKey)
	sum := sha256.Sum256(append([]byte(rebaselineDetachedDomain), body...))
	if !ok || !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return SignedRebaselineDetachedValidation{}, errRebaselineValidation
	}
	return r, nil
}

// rebaselinePermitMismatch names the first failed permit check so the
// validator observation shows why a granted permit was refused locally.
func rebaselinePermitMismatch(b RebaselineValidationBody, pin *ecdsa.PublicKey, workspace, graph, node, proof, recovery string, now time.Time) string {
	switch {
	case pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil || !pin.Curve.IsOnCurve(pin.X, pin.Y):
		return "permit_pin_invalid"
	case b.Version != 1:
		return "permit_version"
	case b.Audience != rebaselineValidationAudience:
		return "permit_audience"
	case b.Workspace != workspace:
		return "permit_workspace"
	case b.GraphID != graph:
		return "permit_graph"
	case b.Validator.NodeID != node:
		return "permit_validator_node"
	case b.Validator.ProofFingerprint != proof:
		return "permit_proof_fingerprint"
	case b.Validator.RecoveryFingerprint != recovery:
		return "permit_recovery_fingerprint"
	case !ValidatorModeMatches(b.Validator.Mode, b.SourceNode, node):
		return "permit_validator_mode:" + b.Validator.Mode
	case b.SnapshotID != "rb-"+b.OperationID || b.KeyID != "rb-data-"+b.OperationID:
		return "permit_snapshot_or_key_id"
	case b.Generation != 1 || b.KeyEpoch == 0 || b.PolicyEpoch == 0 || b.PolicyEpoch > 1<<53-1:
		return "permit_epoch"
	case b.ExpiresAt <= now.Unix():
		return "permit_expired"
	case b.ExpiresAt > now.Add(time.Duration(snapshotstream.StagedBaselineWindowMaxSeconds)*time.Second).Unix():
		return "permit_expiry_beyond_window"
	}
	return ""
}
