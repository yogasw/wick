//go:build linux && !android

package main

import (
	"context"
	"os"
	"path/filepath"
	"syscall"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func physicalScratchEmpty(p nodeBaselinePolicy) error {
	if err := productionScratch(p, true); err != nil {
		return err
	}
	entries, err := os.ReadDir(p.Capture.Scratch)
	if err != nil || len(entries) != 0 {
		return sqlitepages.ErrCapture
	}
	return nil
}
func capturePhysicalSource(ctx context.Context, p nodeBaselinePolicy, authorize func(context.Context) error, targetSchema string) (f *os.File, cleanup func() error, retErr error) {
	if authorize == nil || authorize(ctx) != nil || physicalScratchEmpty(p) != nil {
		return nil, nil, sqlitepages.ErrCapture
	}
	initial, err := os.Stat(p.Capture.Scratch)
	if err != nil {
		return nil, nil, sqlitepages.ErrCapture
	}
	var path string
	verifiedDrift := false
	retErr = withCoordinatedCoreSourceLease(ctx, p, func(leaseCtx context.Context, recheck func(context.Context) error) error {
		guard := func(c context.Context) error {
			now, err := os.Stat(p.Capture.Scratch)
			if err != nil || !os.SameFile(initial, now) || recheck(c) != nil || productionScratch(p, false) != nil {
				return sqlitepages.ErrCapture
			}
			return nil
		}
		if err := guard(leaseCtx); err != nil {
			return err
		}
		dir, err := os.MkdirTemp(p.Capture.Scratch, "physical-capture-")
		if err != nil {
			return err
		}
		created, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		cleanup = func() error {
			now, err := os.Lstat(dir)
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil || !os.SameFile(created, now) {
				return sqlitepages.ErrCapture
			}
			return os.RemoveAll(dir)
		}
		path = filepath.Join(dir, "image.sqlite")
		im, err := sqlitepages.CaptureOnline(leaseCtx, p.Capture.Source, path, p.Capture.MaxPlainBytes, guard)
		if err != nil {
			return err
		}
		if err = snapshot.VerifyDetachedSQLiteImage(leaseCtx, path, im.Size, p.Capture.ExpectedSchema); err != nil {
			// The old exact schema never becomes a valid physical delta. Only a
			// separately configured target that independently passes full detached
			// size/header/schema/integrity/FK checks can trigger owner review.
			if targetSchema == p.Capture.ExpectedSchema || !recoveryFingerprint.MatchString(targetSchema) ||
				snapshot.VerifyDetachedSQLiteImage(leaseCtx, path, im.Size, targetSchema) != nil {
				return err
			}
			verifiedDrift = true
		}
		if err = guard(leaseCtx); err != nil {
			return err
		}
		return nil
	})
	if retErr != nil {
		return nil, cleanup, retErr
	}
	if authorize(ctx) != nil {
		return nil, cleanup, sqlitepages.ErrCapture
	}
	if verifiedDrift {
		return nil, cleanup, &sqlitepages.VerifiedSchemaDriftError{TargetSHA256: targetSchema}
	}
	f, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, cleanup, err
	}
	return f, cleanup, nil
}
