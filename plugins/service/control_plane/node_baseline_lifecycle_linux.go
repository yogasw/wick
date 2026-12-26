//go:build linux && !android

package main

import (
	"context"
	"github.com/yogasw/wick/pkg/sqlitelifecycle"
)

// withCoordinatedCoreSourceLease uses the actual core NewGORM/Migrate lease.
// No marker is created or repaired here; an unprovisioned or absent integrated
// core fails closed. Signed source identity is checked before and throughout.
func withCoordinatedCoreSourceLease(ctx context.Context, p nodeBaselinePolicy, run func(context.Context, func(context.Context) error) error) (retErr error) {
	if run == nil || ctx.Err() != nil || exactProductionSource(p) != nil {
		return errProductionBaseline
	}
	lease, err := sqlitelifecycle.AcquireSnapshot(ctx, p.Capture.Source)
	if err != nil || lease == nil {
		return errProductionBaseline
	}
	defer func() {
		if err := lease.Close(); err != nil && retErr == nil {
			retErr = errProductionBaseline
		}
	}()
	if lease.Path() != p.Capture.Source {
		return errProductionBaseline
	}
	check := func(c context.Context) error {
		if c == nil || c.Err() != nil || ctx.Err() != nil || lease.Recheck(c) != nil || exactProductionSource(p) != nil {
			return errProductionBaseline
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return err
	}
	if err := run(ctx, check); err != nil {
		return err
	}
	return check(ctx)
}
