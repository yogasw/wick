package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"time"
)

const maxCommands = 25
const maxCommandOrder = int64(1<<53 - 1)
const commandLifetimeMS = int64(120000)
const commandClockSkewMS = int64(5000)

var errCommand = errors.New("invalid signed management command")

// Command is a verified proposal for the enrolled node; it is not an
// execution or acknowledgement record. Do not apply it without a durable
// command-ID and highest applied connector order fence and a fresh policy check at dispatch time.
type Command struct {
	ID          string  `json:"id"`
	Workspace   string  `json:"workspace"`
	NodeID      string  `json:"nodeId"`
	Kind        string  `json:"kind"`
	ConnectorID string  `json:"connectorId"`
	Revision    *string `json:"revision"`
	IssuedAt    int64   `json:"issuedAt"`
	Order       int64   `json:"order"`
	ExpiresAt   int64   `json:"expiresAt"`
	Signature   string  `json:"signature"`
}

// Poll returns only authenticated, in-scope, unexpired proposals. An invalid
// member rejects the whole batch. Pin the signing key through trusted
// provisioning; a key provided by a response is not an authorization.
func (s *Session) Poll(ctx context.Context, signingKey *ecdsa.PublicKey) ([]Command, error) {
	if s == nil || s.client == nil || s.seq == nil {
		return nil, errCommand
	}
	if _, err := publicJWK(signingKey); err != nil {
		return nil, errCommand
	}
	key := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).Set(signingKey.X), Y: new(big.Int).Set(signingKey.Y)}
	var reply struct {
		Commands []Command `json:"commands"`
	}
	if err := s.nodePost(ctx, "poll", struct{}{}, &reply); err != nil {
		return nil, err
	}
	if reply.Commands == nil || len(reply.Commands) > maxCommands {
		return nil, errCommand
	}
	now := time.Now().UnixMilli()
	seen := make(map[string]bool, len(reply.Commands))
	var priorOrder int64
	for _, cmd := range reply.Commands {
		if cmd.Order <= priorOrder || seen[cmd.ID] || !verifyCommand(key, cmd, s.client.workspace, s.nodeID, now) {
			return nil, errCommand
		}
		seen[cmd.ID] = true
		priorOrder = cmd.Order
	}
	return reply.Commands, nil
}

func verifyCommand(key *ecdsa.PublicKey, c Command, workspace, node string, now int64) bool {
	if c.Workspace != workspace || c.NodeID != node || !idPattern.MatchString(c.ID) ||
		!idPattern.MatchString(c.ConnectorID) || c.Order <= 0 || c.Order > maxCommandOrder || c.IssuedAt <= 0 ||
		c.IssuedAt > now+commandClockSkewMS || c.ExpiresAt <= now || c.ExpiresAt <= c.IssuedAt ||
		c.ExpiresAt-c.IssuedAt > commandLifetimeMS {
		return false
	}
	switch c.Kind {
	case "connector.add", "connector.configure":
		if c.Revision == nil || !idPattern.MatchString(*c.Revision) {
			return false
		}
	case "connector.pause", "connector.remove":
		if c.Revision != nil {
			return false
		}
	default:
		return false
	}
	if len(c.Signature) != 86 {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(c.Signature)
	if err != nil || len(raw) != 64 {
		return false
	}
	body, err := json.Marshal([]any{"wick-control-plane:command:v2", c.Workspace, c.NodeID,
		c.ID, c.Kind, c.ConnectorID, c.Revision, c.IssuedAt, c.ExpiresAt, c.Order})
	if err != nil {
		return false
	}
	digest := sha256.Sum256(body)
	return ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:]))
}
