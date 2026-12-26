package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"time"
)

const joinSuccessorDomain = "wick/control-plane/join-successor/v1\x00"

type JoinSuccessorHint struct {
	OldTicketHash string `json:"oldTicketHash"`
	NewTicketHash string `json:"newTicketHash"`
}

func (h JoinSuccessorHint) Valid() bool {
	return validToken(h.OldTicketHash) && validToken(h.NewTicketHash) && h.OldTicketHash != h.NewTicketHash
}

type JoinSuccessorBody struct {
	Version                         uint64       `json:"version"`
	Audience                        string       `json:"audience"`
	Workspace                       string       `json:"workspace"`
	GraphID                         string       `json:"graphId"`
	SourceNode                      string       `json:"sourceNode"`
	RecipientNode                   string       `json:"recipientNode"`
	RecipientFingerprint            string       `json:"recipientFingerprint"`
	RecoveryFingerprint             string       `json:"recoveryFingerprint"`
	OldTicketHash                   string       `json:"oldTicketHash"`
	OldDecisionSignature            string       `json:"oldDecisionSignature"`
	Decision                        JoinDecision `json:"decision"`
	PolicyEpoch                     uint64       `json:"policyEpoch"`
	SourceRecoveryFingerprint       string       `json:"sourceRecoveryFingerprint"`
	WorkspaceRecoveryFingerprint    string       `json:"workspaceRecoveryFingerprint"`
	WorkspaceRecoveryEnvelopeSHA256 string       `json:"workspaceRecoveryEnvelopeSHA256"`
	WorkspaceRecoveryKeyID          string       `json:"workspaceRecoveryKeyId"`
	RestoreExpiresAt                int64        `json:"restoreExpiresAt"`
	IssuedAt                        int64        `json:"issuedAt"`
	ExpiresAt                       int64        `json:"expiresAt"`
}
type SignedJoinSuccessor struct {
	Body      JoinSuccessorBody `json:"body"`
	Signature string            `json:"signature"`
}

func verifySuccessorDecision(d JoinDecision, pin *ecdsa.PublicKey) bool {
	if d.ExpiresAt <= 0 || !idPattern.MatchString(d.Workspace) || !idPattern.MatchString(d.SourceNode) ||
		!idPattern.MatchString(d.Dataset) || d.Strategy != "logical-merge" || !joinHash.MatchString(d.GraphID) ||
		!joinHash.MatchString(d.ManifestDigest) || !joinHash.MatchString(d.ReceiptDigest) || !validToken(d.TicketHash) ||
		d.Generation < 1 || d.Generation > 1<<53-1 || d.KeyEpoch < 1 {
		return false
	}
	raw, e := json.Marshal([]any{"wick-database-join-v1", d.Workspace, d.SourceNode, d.Dataset, d.Strategy, d.GraphID, d.TicketHash, d.ExpiresAt, d.ManifestDigest, d.ReceiptDigest, d.Generation, d.KeyEpoch})
	return e == nil && verifySuccessorSignature(pin, raw, d.Signature)
}
func verifySuccessorSignature(pin *ecdsa.PublicKey, raw []byte, sig string) bool {
	if pin == nil || pin.Curve != elliptic.P256() || pin.X == nil || pin.Y == nil || !pin.Curve.IsOnCurve(pin.X, pin.Y) {
		return false
	}
	wire, e := base64.RawURLEncoding.Strict().DecodeString(sig)
	if e != nil || len(wire) != 64 || base64.RawURLEncoding.EncodeToString(wire) != sig {
		return false
	}
	hash := sha256.Sum256(raw)
	return ecdsa.Verify(pin, hash[:], new(big.Int).SetBytes(wire[:32]), new(big.Int).SetBytes(wire[32:]))
}

// Verify exact signed successor against an independently pinned historical
// invitation and same enrolled recipient proof + local recovery public key.
// acceptedAt is current time on first selection; a retained protected
// selector may verify historical evidence at its original acceptance time.
// It grants no live storage request: current exact permit is still required.
func VerifyJoinSuccessor(p SignedJoinSuccessor, pin *ecdsa.PublicKey, old JoinDecision, hint JoinSuccessorHint, node, proof, recovery string, acceptedAt time.Time) error {
	b, d := p.Body, p.Body.Decision
	if !hint.Valid() || !verifySuccessorDecision(old, pin) || !verifySuccessorDecision(d, pin) || b.Version != 1 ||
		b.Audience != "wick-control-plane-join-successor-v1" || b.Workspace != old.Workspace || b.GraphID != old.GraphID ||
		b.SourceNode != old.SourceNode || b.RecipientNode != node || !idPattern.MatchString(node) || node == b.SourceNode ||
		b.RecipientFingerprint != proof || !validToken(proof) || b.RecoveryFingerprint != recovery ||
		!joinHash.MatchString(recovery) || b.OldTicketHash != old.TicketHash || b.OldTicketHash != hint.OldTicketHash ||
		b.OldDecisionSignature != old.Signature || d.TicketHash != hint.NewTicketHash || d.Workspace != old.Workspace ||
		d.GraphID != old.GraphID || d.SourceNode != old.SourceNode || d.Dataset != old.Dataset || d.Strategy != old.Strategy ||
		d.Generation != 1 || d.KeyEpoch <= old.KeyEpoch || d.ManifestDigest == old.ManifestDigest ||
		d.ReceiptDigest == old.ReceiptDigest || b.PolicyEpoch < 1 || b.PolicyEpoch > 1<<53-1 ||
		!joinHash.MatchString(b.SourceRecoveryFingerprint) || !joinHash.MatchString(b.WorkspaceRecoveryFingerprint) ||
		b.SourceRecoveryFingerprint == recovery || b.WorkspaceRecoveryFingerprint == recovery ||
		b.WorkspaceRecoveryFingerprint == b.SourceRecoveryFingerprint ||
		!joinHash.MatchString(b.WorkspaceRecoveryEnvelopeSHA256) ||
		!workspaceRecoveryKeyID.MatchString(b.WorkspaceRecoveryKeyID) || b.IssuedAt <= 0 || old.ExpiresAt > b.IssuedAt ||
		b.IssuedAt > acceptedAt.UnixMilli() || b.ExpiresAt <= acceptedAt.UnixMilli() ||
		b.ExpiresAt-b.IssuedAt > (30*time.Minute).Milliseconds() || d.ExpiresAt < b.IssuedAt ||
		d.ExpiresAt-b.IssuedAt > (5*time.Minute+10*time.Second).Milliseconds() || b.RestoreExpiresAt <= b.ExpiresAt ||
		b.RestoreExpiresAt-b.IssuedAt > (4*time.Hour).Milliseconds() {
		return errJoinProof
	}
	raw, e := json.Marshal(b)
	if e != nil || !verifySuccessorSignature(pin, append([]byte(joinSuccessorDomain), raw...), p.Signature) {
		return errJoinProof
	}
	return nil
}

func (p SignedJoinSuccessor) MatchesRestoreIntent(i JoinRestoreIntent) bool {
	b, d := p.Body, p.Body.Decision
	return i.Workspace == b.Workspace && i.GraphID == b.GraphID && i.TicketHash == d.TicketHash &&
		i.SourceNode == b.SourceNode && i.RecipientNode == b.RecipientNode &&
		i.RecipientFingerprint == b.RecipientFingerprint && i.RecipientRecoveryFingerprint == b.RecoveryFingerprint &&
		i.SourceRecoveryFingerprint == b.SourceRecoveryFingerprint && i.ManifestDigest == d.ManifestDigest &&
		i.ReceiptDigest == d.ReceiptDigest && i.Generation == d.Generation && i.KeyEpoch == d.KeyEpoch &&
		i.PolicyEpoch == b.PolicyEpoch && i.Dataset == d.Dataset &&
		i.WorkspaceRecoveryFingerprint == b.WorkspaceRecoveryFingerprint &&
		i.WorkspaceRecoveryEnvelopeSHA256 == b.WorkspaceRecoveryEnvelopeSHA256 &&
		i.WorkspaceRecoveryKeyID == b.WorkspaceRecoveryKeyID && i.ExpiresAt == b.RestoreExpiresAt
}

// No discovery endpoint: callers must already have the authenticated
// heartbeat exact ticket hint. Server checks exact current enrolled proof.
func (s *Session) ReadJoinSuccessor(ctx context.Context, hint JoinSuccessorHint) (*SignedJoinSuccessor, error) {
	if s == nil || !hint.Valid() {
		return nil, errJoinProof
	}
	var reply struct {
		Successor *SignedJoinSuccessor `json:"successor"`
	}
	if e := s.joinProofCall(ctx, "successor", hint.NewTicketHash, nil, &reply); e != nil {
		return nil, e
	}
	if p := reply.Successor; p != nil && (p.Body.OldTicketHash != hint.OldTicketHash || p.Body.Decision.TicketHash != hint.NewTicketHash || p.Body.Workspace != s.client.workspace || p.Body.RecipientNode != s.nodeID || p.Body.RecipientFingerprint != s.fingerprint) {
		return nil, errJoinProof
	}
	return reply.Successor, nil
}
func (s *Session) PollJoinRecipientChallengeForTicket(ctx context.Context, ticket string) (*JoinRecipientChallenge, error) {
	if s == nil || !validToken(ticket) {
		return nil, errJoinProof
	}
	var reply struct {
		Challenge *JoinRecipientChallenge `json:"challenge"`
	}
	if e := s.joinProofCall(ctx, "recipient", ticket, nil, &reply); e != nil {
		return nil, e
	}
	if c := reply.Challenge; c != nil && (c.Scope.TicketHash != ticket || c.Scope.RecipientNode != s.nodeID || c.Scope.Workspace != s.client.workspace) {
		return nil, errJoinProof
	}
	return reply.Challenge, nil
}
