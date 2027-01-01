package nodeclient

import (
	"context"
	"errors"
)

// SyncTick connects the wire protocol to the durable journal and existing
// incremental worker callback. Call at a bounded interval (at most 2 minutes)
// from the single enrolled node supervisor. ready must independently inspect
// authorization, baseline, cursor and transport health every time. run is
// the same existing delta queue consumer used by scheduled sync.
// This is not called by ordinary heartbeat or service startup.
func (s *Session) SyncTick(ctx context.Context, version string, journal *SyncJournal,
	ready func(context.Context) bool, run func(context.Context) (SyncResult, error)) error {
	if s == nil || s.client == nil || journal == nil || ready == nil || run == nil ||
		journal.workspace != s.client.workspace || journal.nodeID != s.nodeID {
		return errors.New("invalid native sync controller")
	}
	reply, err := s.SyncHeartbeat(ctx, version, ready(ctx), nil)
	if err != nil || reply.Request == nil {
		return err
	}
	receipt, err := journal.Handle(ctx, *reply.Request, func(jobctx context.Context) (SyncResult, error) {
		if !ready(jobctx) {
			return SyncFailed, errors.New("incremental sync unavailable")
		}
		return run(jobctx)
	})
	if err != nil {
		return err
	}
	// Do not advertise readiness until the next poll. A second owner request
	// delivered with the same acknowledgment would otherwise be discarded.
	_, err = s.SyncHeartbeat(ctx, version, false, &receipt)
	return err
}
