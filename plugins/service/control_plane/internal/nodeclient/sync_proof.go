package nodeclient

import (
	"context"
	"encoding/json"
	"regexp"
)

const syncProofPath = "/__wick-private/enrolled-sync/proof"
const maxSyncCiphertext = 33 * 1024 * 1024

var syncID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
var syncDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// SyncIntent is the exact normalized bounded-snapshot scope signed for private
// staging. The JSON field order is part of the protocol. A GET omits length.
type SyncIntent struct {
	Action     string `json:"action"`
	Workspace  string `json:"workspace"`
	Dataset    string `json:"dataset"`
	SourceNode string `json:"source_node"`
	ActorNode  string `json:"actor_node"`
	Generation uint64 `json:"generation"`
	KeyVersion uint32 `json:"key_version"`
	Digest     string `json:"digest"`
	ByteLength int    `json:"byteLength,omitempty"`
}

func validSyncID(value string) bool {
	return syncID.MatchString(value) && value != "." && value != ".."
}

func (i SyncIntent) valid() bool {
	return idPattern.MatchString(i.Workspace) && validSyncID(i.Dataset) &&
		validSyncID(i.SourceNode) && idPattern.MatchString(i.ActorNode) &&
		i.Generation > 0 && i.Generation <= maxSequence && i.KeyVersion > 0 && syncDigest.MatchString(i.Digest) &&
		(i.Action == "get" && i.ByteLength == 0 ||
			i.Action == "put" && i.ActorNode == i.SourceNode && i.ByteLength > 17 && i.ByteLength <= maxSyncCiphertext)
}

// SyncAuthorization is the serialized private Coordinator credential. Never
// log or persist its JSON; it contains the node bearer and one exact proof.
type SyncAuthorization struct {
	nodeID   string
	token    string
	sequence uint64
	proof    string
}

func (SyncAuthorization) String() string     { return "nodeclient.SyncAuthorization(redacted)" }
func (a SyncAuthorization) GoString() string { return a.String() }

func (a SyncAuthorization) MarshalJSON() ([]byte, error) {
	if !idPattern.MatchString(a.nodeID) || !validToken(a.token) || a.sequence == 0 || len(a.proof) != 86 {
		return nil, errDeviceProof
	}
	return json.Marshal(struct {
		NodeID   string `json:"nodeId"`
		Token    string `json:"token"`
		Sequence uint64 `json:"sequence"`
		Proof    string `json:"proof"`
	}{a.nodeID, a.token, a.sequence, a.proof})
}

// UseSyncAuthorization signs one exact snapshot intent and keeps management
// operations serialized until a trusted private transport returns. The callback
// must make one synchronous, deadline-bound submission, never re-enter the
// session, log the proof, or retry it. Retries need a new signed sequence.
func (s *Session) UseSyncAuthorization(ctx context.Context, i SyncIntent, submit func(context.Context, SyncAuthorization, SyncIntent) error) error {
	if s == nil || s.client == nil || s.client.device == nil ||
		s.client.device.fingerprint != s.fingerprint || !validToken(s.token) ||
		submit == nil || !i.valid() || i.Workspace != s.client.workspace || i.ActorNode != s.nodeID {
		return errDeviceProof
	}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	return s.withNodeSequence(ctx, func(sequence uint64) error {
		body, err := json.Marshal(i)
		if err != nil {
			return errDeviceProof
		}
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, s.token, sequence, body)
		proof, err := s.client.device.signDeviceInput(input)
		clear(input)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return submit(ctx, SyncAuthorization{s.nodeID, s.token, sequence, proof}, i)
	})
}
