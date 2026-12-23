// Package syncrunner composes the native encrypted delta publisher, durable
// queue and proof-bound heartbeat without activating a service or opening any
// source database automatically.
package syncrunner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitedelta"
)

const MaxSelectedStreams = 16

var ErrNotReady = errors.New("authorized incremental sync unavailable")

type Stream struct {
	Database *sql.DB
	Scope    sqlitedelta.Scope
	// Authorize checks independently trusted current destination and policy.
	Authorize sqlitedelta.Authorizer
	// VerifyFence must check a durable baseline receipt, exact selected source
	// scope and comprehensive source writer fence. Neither configured fields
	// nor a successful bucket/heartbeat are a sufficient implementation.
	VerifyFence sqlitedelta.Authorizer
	// VerifyTransport independently verifies current private delivery health,
	// including when the outbox is empty. A nil callback is not readiness.
	VerifyTransport sqlitedelta.Authorizer
	Codec           *sqlitedelta.DeltaCodec
	Receiver        *ecdsa.PublicKey
	Transport       sqlitedelta.PrivateDeltaTransport
}

type Runner struct {
	mu      sync.Mutex
	streams []Stream
}

func New(streams []Stream) (*Runner, error) {
	if len(streams) == 0 || len(streams) > MaxSelectedStreams {
		return nil, ErrNotReady
	}
	cloned := slices.Clone(streams)
	seen := map[string]bool{}
	for i := range cloned {
		s := &cloned[i]
		if s.Database == nil || s.Authorize == nil || s.VerifyFence == nil || s.VerifyTransport == nil || s.Codec == nil || s.Receiver == nil || s.Receiver.Curve != elliptic.P256() || s.Receiver.X == nil || s.Receiver.Y == nil || !elliptic.P256().IsOnCurve(s.Receiver.X, s.Receiver.Y) || s.Transport == nil || s.Scope.Stream == "" || s.Scope.Workspace != cloned[0].Scope.Workspace || s.Scope.Source != cloned[0].Scope.Source || seen[s.Scope.Stream] {
			return nil, ErrNotReady
		}
		seen[s.Scope.Stream] = true
		s.Scope.Columns = slices.Clone(s.Scope.Columns)
	}
	return &Runner{streams: cloned}, nil
}
func (s Stream) check(ctx context.Context, scope sqlitedelta.Scope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	copy := scope
	copy.Columns = slices.Clone(scope.Columns)
	if err := s.Authorize(ctx, copy); err != nil {
		return err
	}
	copy = scope
	copy.Columns = slices.Clone(scope.Columns)
	if err := s.VerifyFence(ctx, copy); err != nil {
		return err
	}
	copy = scope
	copy.Columns = slices.Clone(scope.Columns)
	return s.VerifyTransport(ctx, copy)
}
func (r *Runner) preflight(ctx context.Context) error {
	if r == nil || len(r.streams) == 0 {
		return ErrNotReady
	}
	for _, s := range r.streams {
		scope := s.Scope
		scope.Columns = slices.Clone(scope.Columns)
		if err := s.check(ctx, scope); err != nil {
			return err
		}
		if err := sqlitedelta.CheckDeltaSpool(ctx, s.Database); err != nil {
			return err
		}
		next, err := sqlitedelta.Next(ctx, s.Database, s.Scope)
		if err != nil {
			return err
		}
		if next != nil {
			clear(next.Payload)
		}
	}
	return nil
}

func (r *Runner) Ready(ctx context.Context) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.preflight(ctx) == nil
}

// Run attempts at most one FIFO head per selected stream. Only an ACK that
// passes EncryptedPublisher's exact receiver signature and RunNext's cursor
// transaction returns published. Missing baseline, revocation, corruption or
// transport error returns failed; this code has no snapshot call or fallback.
func (r *Runner) Run(ctx context.Context) (nodeclient.SyncResult, error) {
	if r == nil {
		return nodeclient.SyncFailed, ErrNotReady
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.preflight(ctx); err != nil {
		return nodeclient.SyncFailed, err
	}
	result := nodeclient.SyncUpToDate
	for _, s := range r.streams {
		publish := s.Codec.EncryptedPublisher(s.Receiver, sqlitedelta.SQLitePreparedDelta(s.Database), s.Transport)
		sent, err := sqlitedelta.RunNext(ctx, s.Database, s.Scope, s.check, publish)
		if err != nil {
			return nodeclient.SyncFailed, err
		}
		if sent {
			result = nodeclient.SyncPublished
		}
	}
	return result, nil
}

// Supervisor is the explicit enrolled daemon lifecycle seam, not startup
// configuration. The caller owns the existing exclusive device state lock,
// protected session, journal, current durable fence and authorized stream list.
// It serializes the scheduled pass with manual request consumption.
type Supervisor struct {
	Session *nodeclient.Session
	Journal *nodeclient.SyncJournal
	Runner  *Runner
	Version string
	mu      sync.Mutex
}

func (s *Supervisor) Tick(ctx context.Context) error {
	if s == nil || s.Session == nil || s.Journal == nil || s.Runner == nil {
		return ErrNotReady
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, stream := range s.Runner.streams {
		if !s.Session.MatchesSyncScope(stream.Scope.Workspace, stream.Scope.Source, s.Version, s.Journal) {
			return ErrNotReady
		}
	}
	_, scheduledErr := s.Runner.Run(ctx)
	heartbeatErr := s.Session.SyncTick(ctx, s.Version, s.Journal, func(ctx context.Context) bool {
		return scheduledErr == nil && s.Runner.Ready(ctx)
	}, s.Runner.Run)
	if scheduledErr != nil {
		return scheduledErr
	}
	return heartbeatErr
}
func (s *Supervisor) Serve(ctx context.Context, interval time.Duration) error {
	if interval < 30*time.Second || interval > 2*time.Minute {
		return ErrNotReady
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A failed cycle exits for the owner/supervisor to back off and restart;
		// never a tight retry loop or implicit baseline replacement.
		if err := s.Tick(ctx); err != nil {
			return err
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
