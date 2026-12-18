package portability

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrReauthorizationTransaction = errors.New("reauthorization transaction did not commit")

// ReauthorizationSQLiteHooks are supplied by the trusted owner/provider
// adapter. All data access must use tx; no external mutation is safe inside
// the transaction. Store receives only the verified, approved new lineage.
type ReauthorizationSQLiteHooks struct {
	Load   func(context.Context, *sql.Tx, string) (RefreshState, error)
	Verify func(context.Context, *sql.Tx, RefreshReauthorizationRequest) error
	// Store must compare and set expected -> tombstone and insert both the
	// unused next lineage and its sealed credential. Any conflict is an error.
	Store func(context.Context, *sql.Tx, RefreshState, RefreshState, RefreshState) error
}

// CommitRefreshReauthorization connects the pure planner to one destination
// SQLite transaction. Production owner/provider routing is outside this
// layer. enabled must come from trusted operator policy; never request input.
func CommitRefreshReauthorization(ctx context.Context, db *sql.DB, enabled bool, now time.Time, req RefreshReauthorizationRequest, hooks ReauthorizationSQLiteHooks) error {
	if !enabled || db == nil || hooks.Load == nil || hooks.Verify == nil || hooks.Store == nil {
		return ErrOwnerReauthorization
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrReauthorizationTransaction
	}
	defer tx.Rollback()

	current, err := hooks.Load(ctx, tx, req.PreviousLineage)
	if err != nil {
		return ErrOwnerReauthorization
	}
	tombstone, next, err := PlanRefreshReauthorization(ctx, now, current, req, func(ctx context.Context, checked RefreshReauthorizationRequest) error {
		return hooks.Verify(ctx, tx, checked)
	})
	if err != nil {
		return err
	}
	if hooks.Store(ctx, tx, current, tombstone, next) != nil || ctx.Err() != nil {
		return ErrReauthorizationTransaction
	}
	if tx.Commit() != nil {
		return ErrReauthorizationTransaction
	}
	return nil
}
