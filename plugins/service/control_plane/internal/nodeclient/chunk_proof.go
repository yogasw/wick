package nodeclient

import (
	"context"
	"encoding/json"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

type ChunkSyncIntent = chunkwire.Intent

// UseChunkAuthorization signs the exact compact operation under the same
// enrolled-sync proof path and durable sequence as other private sync RPCs.
func (s *Session) UseChunkAuthorization(ctx context.Context, workspace, node string, i ChunkSyncIntent, submit func(context.Context, SyncAuthorization, ChunkSyncIntent) error) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || submit == nil || !i.Valid() || i.Workspace != workspace || i.ActorNode != node || workspace != s.client.workspace || node != s.nodeID {
		return errDeviceProof
	}
	// Copy input so the approved exact index cannot change during callback.
	if i.Index != nil {
		index := *i.Index
		i.Index = &index
	}
	limit := requestLimit
	if i.Action == "ensure" || i.Action == "ensure_range" {
		limit = compactChunkRequestLimit
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return s.withNodeSequence(ctx, func(sequence uint64) error {
		body, err := json.Marshal(i)
		if err != nil {
			return errDeviceProof
		}
		input := deviceProofInput(workspace, node, syncProofPath, s.token, sequence, body)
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
