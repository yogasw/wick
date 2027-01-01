package portability

import (
	"errors"
	"math"
	"time"
)

const MaxRefreshWindow = 2 * time.Minute

var (
	ErrRefreshBinding  = errors.New("refresh is not authorized for this node")
	ErrRefreshPending  = errors.New("a refresh may already have changed the provider token")
	ErrRefreshFence    = errors.New("refresh fence is no longer current")
	ErrRefreshRecovery = errors.New("uncertain refresh requires reauthorization before failover")
)

// RefreshState is the per-lineage record owned by the authoritative store.
// Persist it before issuing a refresh, with serializable or compare-and-set
// semantics. A process-local mutex is not sufficient.
type RefreshState struct {
	LineageID string
	OwnerNode string
	Fence     uint64
	Current   *RefreshAttempt
	Revoked   bool
}

type RefreshAttempt struct {
	Fence             uint64
	Deadline          time.Time
	CredentialVersion uint64
}

// BeginRefresh fences a single external request. Do not start another refresh
// after the deadline: the external provider may already have rotated the token.
func (s RefreshState) BeginRefresh(now time.Time, lineage, node string, version uint64, ttl time.Duration) (RefreshState, error) {
	if s.Revoked || s.LineageID == "" || s.LineageID != lineage ||
		s.OwnerNode == "" || s.OwnerNode != node {
		return s, ErrRefreshBinding
	}
	if s.Current != nil {
		return s, ErrRefreshPending
	}
	if now.IsZero() || ttl <= 0 || ttl > MaxRefreshWindow || version == 0 || s.Fence == math.MaxUint64 {
		return s, ErrMetadata
	}
	s.Fence++
	s.Current = &RefreshAttempt{Fence: s.Fence, Deadline: now.Add(ttl), CredentialVersion: version}
	return s, nil
}

// CompleteRefresh checks the expected old credential version and fence. The
// caller must persist s together with the new credential/version atomically.
// Expiration alone doesn't grant another owner permission to refresh.
func (s RefreshState) CompleteRefresh(now time.Time, lineage, node string, fence, previousVersion, newVersion uint64) (RefreshState, error) {
	if s.Revoked || s.OwnerNode == "" || s.OwnerNode != node || s.LineageID == "" || s.LineageID != lineage {
		return s, ErrRefreshBinding
	}
	if s.Current == nil || s.Fence != fence || s.Current.Fence != fence ||
		s.Current.CredentialVersion != previousVersion || newVersion <= previousVersion {
		return s, ErrRefreshFence
	}
	if now.IsZero() || !now.Before(s.Current.Deadline) {
		return s, ErrRefreshRecovery
	}
	s.Current = nil
	return s, nil
}

// Revoke permanently blocks stale results for the lineage. Successful
// reconnect creates a new explicitly authorized lineage, never clears this
// tombstone. The provider token should also be revoked at its issuer.
func (s RefreshState) Revoke() RefreshState {
	s.Revoked = true
	s.Current = nil
	return s
}
