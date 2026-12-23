package nodeclient

import (
	"context"
	"errors"
	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/logicalmerge"
	"reflect"
	"sync"
	"time"
)

// LogicalSupervisor connects actual scoped core capture, durable outbox and
// the connected runner. Profiles must be verified by the caller against the
// approved cohort/keys; it never scans arbitrary DB rows or captures secrets.
type LogicalSupervisor struct {
	Runner        *LogicalRunner
	Capture       func(context.Context, replica.Key) (replica.CaptureResult, error)
	SealSettings  func(context.Context, replica.Revision) (replica.SealSettingsResult, error)
	Keys          []replica.Key
	Recipients    []replica.RecipientPublic
	Authorize     replica.AuthorizeEnvelope
	VerifyProfile func(context.Context) error
	mu            sync.Mutex
	next          int
}
type LogicalSupervisorTick struct {
	Delivery LogicalTick
	Captured bool
}

func (s *LogicalSupervisor) Tick(ctx context.Context) (LogicalSupervisorTick, error) {
	var result LogicalSupervisorTick
	if s == nil || s.Runner == nil || !s.Runner.RemoteApply || s.Runner.CorePrepare == nil || s.Capture == nil || s.VerifyProfile == nil || s.Authorize == nil || len(s.Keys) == 0 || len(s.Keys) > 1024 || len(s.Recipients) != 2 {
		return result, errLogicalSync
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.VerifyProfile(ctx) != nil {
		return result, errLogicalSync
	}
	r := s.Runner
	tick, e := r.Tick(ctx)
	result.Delivery = tick
	if e != nil || !tick.CaughtUp || tick.Published {
		return result, e
	}
	if pending, e := r.Journal.Pending(ctx); e != nil || pending != nil {
		return result, e
	}
	for i := 0; i < len(s.Keys); i++ {
		idx := (s.next + i) % len(s.Keys)
		k := s.Keys[idx]
		if !replica.LogicalMetadataKey(k) {
			return result, errLogicalSync
		}
		var head *logicalmerge.StagedHead
		conflicted := false
		for _, h := range tick.Heads {
			if h.Key != k {
				continue
			}
			if h.Conflict || h.Deleted || head != nil {
				conflicted = true
				break
			}
			v := h
			head = &v
		}
		if conflicted {
			continue
		}
		if head != nil {
			artifact, e := r.Journal.Inbox(ctx, head.RevisionID)
			if e != nil {
				return result, e
			}
			ack, e := r.Journal.CoreAcknowledged(ctx, artifact.Delivery)
			if e != nil {
				return result, e
			}
			if !ack {
				continue
			}
		}
		s.next = (idx + 1) % len(s.Keys)
		if replica.ConnectorSettingKey(k) {
			if s.SealSettings == nil {
				return result, errLogicalSync
			}
			next, e := r.Journal.NextActorSequence(ctx, k, r.AuthorityPin, r.Policy)
			if e != nil {
				return result, e
			}
			draft := replica.Revision{Workspace: r.Session.client.workspace, Actor: r.Session.nodeID, Key: k, Seq: next, Epoch: s.Recipients[0].Grant.GrantEpoch}
			if head != nil {
				draft.Parents = []string{head.RevisionID}
			} else if next != 1 {
				return result, errLogicalSync
			}
			value, e := s.SealSettings(ctx, draft)
			if e != nil {
				return result, e
			}
			if value.Status == "waiting" || value.Status == "unchanged" {
				if value.Publication != nil {
					return result, errLogicalSync
				}
				return result, nil
			}
			if value.Status != "sealed" || value.Publication == nil || s.VerifyProfile(ctx) != nil {
				return result, errLogicalSync
			}
			pub, e := replica.ValidateOutgoingLogical(*value.Publication, r.Graph, draft.Workspace, draft.Actor)
			if e != nil || pub.Revision.Key != k || pub.Revision.Seq != draft.Seq || pub.Revision.Epoch != draft.Epoch || !reflect.DeepEqual(pub.Revision.Parents, draft.Parents) {
				return result, errLogicalSync
			}
			if _, e = r.Journal.Enqueue(ctx, *value.Publication); e != nil {
				return result, e
			}
			result.Captured = true
			return result, nil
		}
		// One capture per tick. Unavailable local row or policy is not an auto-delete.
		value, e := s.Capture(ctx, k)
		if e != nil {
			return result, e
		}
		if value.Key == k && value.Status == "awaiting-initial" && value.Metadata == (replica.Metadata{}) {
			return result, nil
		}
		if value.Status != "" || value.Key != k || !replica.ValidMetadata(k, value.Metadata) || s.VerifyProfile(ctx) != nil {
			return result, errLogicalSync
		}
		if head != nil && head.Metadata != nil && reflect.DeepEqual(*head.Metadata, value.Metadata) {
			return result, nil
		}
		next, e := r.Journal.NextActorSequence(ctx, k, r.AuthorityPin, r.Policy)
		if e != nil {
			return result, e
		}
		draft := replica.Revision{Workspace: r.Session.client.workspace, Actor: r.Session.nodeID, Key: k, Seq: next, Epoch: s.Recipients[0].Grant.GrantEpoch}
		if head != nil {
			draft.Parents = []string{head.RevisionID}
		} else if next != 1 {
			return result, errLogicalSync
		}
		prior, e := r.Journal.FindCapture(ctx, draft)
		if e != nil {
			return result, e
		}
		if prior != nil {
			return result, nil
		}
		sealed, e := replica.SealMetadataRevision(ctx, draft, value.Metadata, s.Recipients, s.Authorize)
		if e != nil {
			return result, e
		}
		out, e := replica.PrepareLogicalPublication(r.Graph, sealed)
		if e != nil {
			return result, e
		}
		if s.VerifyProfile(ctx) != nil {
			return result, errLogicalSync
		}
		if _, e = r.Journal.Enqueue(ctx, out); e != nil {
			return result, e
		}
		result.Captured = true
		return result, nil
	}
	return result, nil
}

// Serve uses a bounded interval and exponential error backoff, respecting
// Gate Retry-After. Context cancellation stops cleanly; journal survives.
func (s *LogicalSupervisor) Serve(ctx context.Context, interval time.Duration, report func(LogicalSupervisorTick, error)) error {
	if interval < time.Minute || interval > time.Hour {
		return errLogicalSync
	}
	failures := 0
	for ctx.Err() == nil {
		tick, e := s.Tick(ctx)
		if report != nil {
			report(tick, e)
		}
		delay := interval
		if e != nil {
			failures = min(failures+1, 5)
			delay = min(time.Hour, interval*time.Duration(1<<failures))
			var limited *LogicalRateLimit
			if errors.As(e, &limited) && limited.RetryAfter > delay {
				delay = min(time.Hour, limited.RetryAfter)
			}
		} else {
			failures = 0
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
	return nil
}

func (s *LogicalSupervisor) SetRotation(n int) {
	if n >= 0 {
		s.next = n
	}
}
func (s *LogicalSupervisor) Rotation() int { return s.next }
