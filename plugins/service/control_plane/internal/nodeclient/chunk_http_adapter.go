package nodeclient

import (
	"context"
	"encoding/json"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func SessionChunkAuthorizer(session *Session) snapshotstream.AuthorizeChunkRequest {
	return func(ctx context.Context, workspace, sender string, i ChunkSyncIntent, submit func(context.Context, []byte) error) error {
		return session.UseChunkAuthorization(ctx, workspace, sender, i, func(proofCtx context.Context, a SyncAuthorization, _ ChunkSyncIntent) error {
			raw, err := json.Marshal(a)
			if err != nil {
				return err
			}
			defer clear(raw)
			return submit(proofCtx, raw)
		})
	}
}
