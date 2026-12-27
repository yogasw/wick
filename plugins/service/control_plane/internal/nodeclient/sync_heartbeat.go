package nodeclient

import (
	"context"
	"errors"
	"time"
)

// SyncRequest is an owner request to drain the existing incremental queue.
// It is not authorization to send a baseline, another dataset, or a command.
type SyncRequest struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	ExpiresAt int64  `json:"expiresAt"`
}

type SyncResult string

const (
	SyncPublished SyncResult = "published"
	SyncUpToDate  SyncResult = "up_to_date"
	SyncFailed    SyncResult = "failed"
)

type SyncReceipt struct {
	ID     string     `json:"id"`
	Result SyncResult `json:"result"`
}

type SyncHeartbeatReply struct {
	Node          Node         `json:"node"`
	Request       *SyncRequest `json:"syncRequest,omitempty"`
	ReceiptStatus string       `json:"syncReceiptStatus,omitempty"`
}

// A wake hint is advisory metadata about an existing owner request, never
// the delivered job or permission to start a physical operation.
func validSyncWake(r *SyncRequest, now time.Time, seen int64) bool {
	const maxLifetime = int64((10 * time.Minute) / time.Millisecond)
	return r != nil && idPattern.MatchString(r.ID) && r.Kind == "delta" && seen > 0 &&
		r.ExpiresAt > now.UnixMilli() && r.ExpiresAt-now.UnixMilli() <= maxLifetime &&
		r.ExpiresAt > seen && r.ExpiresAt-seen <= maxLifetime
}

func validSyncReceipt(r *SyncReceipt) bool {
	return r != nil && idPattern.MatchString(r.ID) &&
		(r.Result == SyncPublished || r.Result == SyncUpToDate || r.Result == SyncFailed)
}

// SyncHeartbeat uses the same proof-bound sequence as ordinary heartbeat.
// The runtime must derive ready from live authorized baseline/cursor/transport
// state, not user config. Only send a persisted result for an already handled
// request; retain it when this call fails or no acknowledgment is received.
// Callers must durably deduplicate Request.ID and enforce its expiration
// before each incremental run. No CLI or startup advertises readiness here.
func (s *Session) SyncHeartbeat(ctx context.Context, version string, ready bool, receipt *SyncReceipt) (SyncHeartbeatReply, error) {
	var reply SyncHeartbeatReply
	if s == nil || s.client == nil || s.client.device == nil || !displayVersion(version) ||
		(receipt != nil && !validSyncReceipt(receipt)) {
		return reply, errors.New("invalid proof-bound sync heartbeat")
	}
	if receipt != nil {
		copy := *receipt
		receipt = &copy
	}
	request := struct {
		Version string       `json:"version"`
		Ready   bool         `json:"deltaSyncReady"`
		Receipt *SyncReceipt `json:"syncReceipt,omitempty"`
	}{version, ready, receipt}
	if err := s.nodePost(ctx, "heartbeat", request, &reply); err != nil {
		return SyncHeartbeatReply{}, err
	}
	node := reply.Node
	if node.ID != s.nodeID || node.Fingerprint != s.fingerprint || node.Platform != s.platform ||
		node.RevokedAt != nil || node.LastSeen == nil || *node.LastSeen <= 0 || node.Version == nil || *node.Version != version {
		return SyncHeartbeatReply{}, errors.New("sync heartbeat response did not match the device")
	}
	if receipt == nil && reply.ReceiptStatus != "" ||
		receipt != nil && reply.ReceiptStatus != "recorded" && reply.ReceiptStatus != "expired" {
		return SyncHeartbeatReply{}, errors.New("sync receipt status not confirmed")
	}
	if r := reply.Request; r != nil {
		now := time.Now().UnixMilli()
		const maxLifetime = int64((10 * time.Minute) / time.Millisecond)
		if !ready || !idPattern.MatchString(r.ID) || r.Kind != "delta" ||
			r.ExpiresAt <= now || r.ExpiresAt-now > maxLifetime ||
			r.ExpiresAt <= *node.LastSeen || r.ExpiresAt-*node.LastSeen > maxLifetime ||
			(receipt != nil && r.ID == receipt.ID) {
			return SyncHeartbeatReply{}, errors.New("invalid or expired incremental sync request")
		}
	}
	return reply, nil
}
