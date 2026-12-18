package portability

import (
	"context"
	"errors"
	"time"
)

var ErrOwnerReauthorization = errors.New("owner reauthorization was not verified")

type RefreshReauthorizationRequest struct {
	PreviousLineage string
	PreviousNode    string
	NextLineage     string
	NextNode        string
	PreviousFence   uint64
}

// RefreshReauthorizationVerifier must resolve current authenticated owner
// permissions and independently verify a fresh provider authorization for the
// same account. It must also ensure that the next lineage is unused.
type RefreshReauthorizationVerifier func(context.Context, RefreshReauthorizationRequest) error

// PlanRefreshReauthorization never retries an expired attempt. It returns an
// old tombstone and new lineage only after independently verified owner
// reauthorization. Persist both and the new credential in one transaction
// with compare-and-set on the previous state; there is no automatic failover.
func PlanRefreshReauthorization(ctx context.Context, now time.Time, current RefreshState, req RefreshReauthorizationRequest, verify RefreshReauthorizationVerifier) (RefreshState, RefreshState, error) {
	if verify == nil || ctx.Err() != nil || current.Status(now) != RefreshReauthorizationRequired ||
		current.Current == nil || current.Fence == 0 || current.Current.Fence != current.Fence ||
		req.PreviousLineage != current.LineageID || req.PreviousNode != current.OwnerNode ||
		req.PreviousFence != current.Fence || req.NextLineage == "" || req.NextLineage == current.LineageID || req.NextNode == "" {
		return current, RefreshState{}, ErrOwnerReauthorization
	}
	if verify(ctx, req) != nil || ctx.Err() != nil {
		return current, RefreshState{}, ErrOwnerReauthorization
	}
	return current.Revoke(), RefreshState{LineageID: req.NextLineage, OwnerNode: req.NextNode}, nil
}
