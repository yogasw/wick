package nodeclient

import (
	"context"
	"encoding/base64"
	"errors"
)

const joinRecoveryPublicBytes = 1216

// DatabaseJoinProgress reports only the Gate registry's pending state. It
// does not convey permission to retrieve ciphertext or restore a database.
type DatabaseJoinProgress struct {
	State     string             `json:"state"`
	Successor *JoinSuccessorHint `json:"-"`
}

// ReadDatabaseJoinStatus uses the ordinary proof-bound heartbeat; the opaque
// pairing invitation does not expose any authorization or source details.
func (s *Session) ReadDatabaseJoinStatus(ctx context.Context, version string) (DatabaseJoinProgress, error) {
	return s.joinHeartbeat(ctx, version, nil)
}

// HeartbeatDatabaseJoin binds this exact hybrid recovery public key to the
// enrolled recipient's proof-v1 heartbeat. The key must come from independent
// protected local custody; never pass private key bytes. Retrying with a fresh
// sequence and the same key is allowed, changing it is not.
func (s *Session) HeartbeatDatabaseJoin(ctx context.Context, version string, recoveryPublic []byte) (DatabaseJoinProgress, error) {
	if len(recoveryPublic) != joinRecoveryPublicBytes {
		return DatabaseJoinProgress{}, errors.New("invalid database join recovery key")
	}
	return s.joinHeartbeat(ctx, version, recoveryPublic)
}

func (s *Session) joinHeartbeat(ctx context.Context, version string, recoveryPublic []byte) (DatabaseJoinProgress, error) {
	if s == nil || s.client == nil || s.client.device == nil || !displayVersion(version) {
		return DatabaseJoinProgress{}, errors.New("invalid database join heartbeat")
	}
	var reply struct {
		Node          Node                 `json:"node"`
		DatabaseJoin  DatabaseJoinProgress `json:"databaseJoin"`
		JoinSuccessor *JoinSuccessorHint   `json:"joinSuccessor,omitempty"`
	}
	request := struct {
		Version        string `json:"version"`
		RecoveryPublic string `json:"joinRecoveryPublic,omitempty"`
	}{version, base64.RawURLEncoding.EncodeToString(recoveryPublic)}
	if err := s.nodePost(ctx, "heartbeat", request, &reply); err != nil {
		return DatabaseJoinProgress{}, err
	}
	n := reply.Node
	if n.ID != s.nodeID || n.Fingerprint != s.fingerprint || n.Platform != s.platform ||
		n.RevokedAt != nil || n.LastSeen == nil || n.Version == nil || *n.Version != version {
		return DatabaseJoinProgress{}, errors.New("database join heartbeat response did not match the device")
	}
	if reply.JoinSuccessor != nil && reply.JoinSuccessor.Valid() {
		reply.DatabaseJoin.Successor = reply.JoinSuccessor
	}
	switch reply.DatabaseJoin.State {
	case "awaiting-authority", "awaiting-recovery-proof", "awaiting-artifact", "awaiting-recovery-key", "expired":
		if len(recoveryPublic) > 0 && reply.DatabaseJoin.State == "awaiting-recovery-key" {
			return DatabaseJoinProgress{}, errors.New("database join key was not accepted")
		}
		return reply.DatabaseJoin, nil
	case "":
		if len(recoveryPublic) == 0 {
			return DatabaseJoinProgress{}, nil
		}
		fallthrough
	default:
		return DatabaseJoinProgress{}, errors.New("database join not available")
	}
}
