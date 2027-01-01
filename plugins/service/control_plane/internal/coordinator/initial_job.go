package coordinator

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncplan"
)

var (
	ErrInitialDisabled = errors.New("initial snapshot is disabled")
	ErrInitialDenied   = errors.New("initial snapshot is not authorized")
)

// InitialJob is a trusted, single-stream runner intended to be called by Wick
// after device enrollment. It is not an HTTP handler or a scheduler. Scope
// must come from trusted local configuration and be checked against live
// enrolled-device policy by Allow, not from caller-supplied identity claims.
type InitialJob struct {
	Enabled   bool
	Scope     snapshot.Scope
	Selection syncplan.Selection
	Capture   snapshot.CaptureOptions
	Spool     *Spool
	Backend   BackupBackend
	Allow     func(context.Context, snapshot.Scope) error
	// LoadKey returns caller-owned 32-byte key material scoped to this dataset
	// and key version. The runner clears it. No key is loaded on a resume.
	LoadKey func(context.Context, snapshot.Scope) ([]byte, error)
}

type InitialResult struct {
	Digest           string
	AlreadyPublished bool
}

// Run captures at most the first generation for one explicitly authorized
// device. The spool survives restarts and its first saved ciphertext is
// authoritative for retries. It cannot start a new generation, enable
// scheduling, or grant permission to read or restore the result.
func (j InitialJob) Run(ctx context.Context) (InitialResult, error) {
	var empty InitialResult
	if !j.Enabled {
		return empty, ErrInitialDisabled
	}
	if !validScope(j.Scope) || j.Scope.Generation != 1 {
		return empty, ErrInvalidBackup
	}
	if err := syncplan.RequireFullCapture(j.Selection); err != nil {
		return empty, err
	}
	if j.Spool == nil || j.Spool.db == nil || j.Backend == nil || j.Allow == nil {
		return empty, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*workLimit)
	defer cancel()
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if j.Allow(ctx, j.Scope) != nil {
			return ErrInitialDenied
		}
		return ctx.Err()
	}
	if err := check(); err != nil {
		return empty, err
	}

	saved, pending, err := j.inspect(ctx)
	if err != nil {
		return empty, err
	}
	if saved != "" && !pending {
		return InitialResult{Digest: saved, AlreadyPublished: true}, nil
	}
	if saved == "" {
		if !filepath.IsAbs(j.Capture.Source) || !filepath.IsAbs(j.Capture.Scratch) || j.LoadKey == nil {
			return empty, ErrUnavailable
		}
		err := j.captureOnce(ctx, check)
		if err != nil && !errors.Is(err, ErrStale) {
			return empty, err
		}
		// Another runner may have prepared or even acknowledged the same scope.
		// Never publish our losing capture; reload the exact winning object.
		saved, pending, err = j.inspect(ctx)
		if err != nil {
			return empty, err
		}
		if saved == "" {
			return empty, ErrUnavailable
		}
		if !pending {
			return InitialResult{Digest: saved, AlreadyPublished: true}, nil
		}
	}
	p, err := j.Spool.load(ctx, j.Scope.Workspace, j.Scope.Dataset, j.Scope.SourceNode)
	if err != nil {
		return empty, err
	}
	if p == nil {
		digest, remaining, err := j.inspect(ctx)
		if err != nil {
			return empty, err
		}
		if saved == digest && !remaining {
			return InitialResult{Digest: digest, AlreadyPublished: true}, nil
		}
		return empty, ErrUnavailable
	}
	defer p.Release()
	if p.intent.Scope != j.Scope || p.intent.Digest != saved {
		return empty, ErrStale
	}
	if err := check(); err != nil {
		return empty, err
	}
	if err := Publish(ctx, j.Backend, p, 0); err != nil {
		return empty, err
	}
	// Commit is authoritative and idempotent. A lost reply (remote commit or
	// local acknowledgment) leaves the same bytes unless someone already
	// acknowledged them. The predicate cannot touch a newer generation.
	_, err = j.Spool.db.ExecContext(ctx, `UPDATE main.wick_cp_publish_spool SET ciphertext=NULL
  WHERE workspace=? AND dataset=? AND source_node=? AND generation=1 AND key_version=? AND digest=?`,
		j.Scope.Workspace, j.Scope.Dataset, j.Scope.SourceNode, j.Scope.KeyVersion, saved)
	if err != nil {
		return empty, ErrUnavailable
	}
	return InitialResult{Digest: saved}, nil
}

func (j InitialJob) captureOnce(ctx context.Context, check func() error) error {
	key, err := j.LoadKey(ctx, j.Scope)
	defer clear(key)
	if err != nil || len(key) != 32 {
		return ErrUnavailable
	}
	if err := check(); err != nil {
		return err
	}
	p, err := Prepare(ctx, j.Selection, j.Capture, key, j.Scope)
	if err != nil {
		return err
	}
	defer p.Release()
	if err := check(); err != nil {
		return err
	}
	return j.Spool.Save(ctx, p)
}

func (j InitialJob) inspect(ctx context.Context) (string, bool, error) {
	var generation uint64
	var version uint32
	var pending bool
	var digest string
	err := j.Spool.db.QueryRowContext(ctx, `SELECT generation,key_version,digest,ciphertext IS NOT NULL
  FROM main.wick_cp_publish_spool WHERE workspace=? AND dataset=? AND source_node=?`,
		j.Scope.Workspace, j.Scope.Dataset, j.Scope.SourceNode).Scan(&generation, &version, &digest, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil || len(digest) != 64 {
		return "", false, ErrUnavailable
	}
	if generation != 1 || version != j.Scope.KeyVersion {
		return "", false, ErrStale
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", false, ErrUnavailable
	}
	return digest, pending, nil
}
