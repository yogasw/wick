package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

var (
	ErrBaselineDenied = errors.New("full SQLite baseline capture not authorized")
	ErrBaselineQuota  = errors.New("full SQLite baseline resource budget unavailable")
	ErrBaselineFence  = errors.New("full SQLite source fence unavailable")
	ErrBaselineExists = errors.New("full SQLite baseline spool already exists; reconcile exact prior intent")
)

// FullBaselineRequest is trusted owner/policy context. Dataset must be "all"
// and PlainBytes initially zero to require measurement of the consistent image.
// The explicit approval must include that full DB scope (not a projected
// dataset), exact source path, destination scope, dedicated ciphertext spool,
// trusted memory scratch, key identity/epoch, and resource budgets.
type FullBaselineRequest struct {
	Source            string
	Scratch           string
	SpoolPath         string
	Scope             snapshotstream.Scope
	Generation        uint64
	KeyEpoch          uint32
	GraphID           string `json:"GraphID,omitempty"`
	PolicyEpoch       uint64 `json:"PolicyEpoch,omitempty"`
	ExpectedSchema    string
	MaxPlainBytes     int64
	SpoolQuotaBytes   int64
	ScratchQuotaBytes int64 // hard upper bound of caller-provisioned tmpfs mount capacity
}

type PreparedFullBaseline struct {
	Intent         snapshotstream.BaselineIntent
	Manifest       snapshotstream.ChunkManifest
	ManifestSHA256 string
}

// FullBaselineDependencies is the privileged, explicit capture seam. No
// default policy, scan for Wick's DB, key selection, fallback key, upload,
// or automatic scheduler is provided by this package.
type FullBaselineDependencies struct {
	Authorize func(context.Context, FullBaselineRequest) error
	// WithSourceFence must hold a source identity/ownership lease through
	// the callback, excluding file replacement, migration, source policy
	// changes and incompatible binary cutovers. It supplies a fresh
	// recheck of the same fence; cancellation ends the attempt. For an
	// online full backup SQLite itself supplies committed WAL snapshot
	// isolation; this is NOT a delta writer fence.
	WithSourceFence func(context.Context, FullBaselineRequest, func(context.Context, func(context.Context) error) error) error
	// ResolveCodec selects the explicitly approved dataset key ID and
	// epoch, with no fallback. Returns in-process vetted native codec,
	// never bytes or a default core/credential-store unwrap key.
	ResolveCodec func(context.Context, FullBaselineRequest) (*snapshotstream.Codec, error)
	// RecordIntent durably records the measured exact intent before
	// sealing. An uncertain result may leave the spool; later recovery
	// must use this independently trusted record, never trust its header.
	RecordIntent func(context.Context, FullBaselineRequest, snapshotstream.BaselineIntent) error
	// RecordPrepared durably records actual sealed manifest/digest for
	// authorized delivery and exact retries before releasing the fence.
	RecordPrepared func(context.Context, FullBaselineRequest, PreparedFullBaseline) error
}

func baselinePathSyntax(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Dir(path) != path
}

func baselineRequestValid(req FullBaselineRequest) bool {
	if !baselinePathSyntax(req.Source) || !baselinePathSyntax(req.Scratch) || !baselinePathSyntax(req.SpoolPath) ||
		req.Source == req.SpoolPath || filepath.Dir(req.SpoolPath) == req.Scratch || req.Scope.Dataset != "all" || req.Scope.PlainBytes != 0 ||
		((req.GraphID != "" || req.PolicyEpoch != 0) && (!offlineDigestValid(req.GraphID) || req.PolicyEpoch == 0 || req.PolicyEpoch > (1<<53)-1)) || req.Generation == 0 || req.Generation > (1<<53)-1 || req.KeyEpoch == 0 || !offlineDigestValid(req.ExpectedSchema) ||
		req.SpoolQuotaBytes <= 0 || req.ScratchQuotaBytes <= 0 {
		return false
	}
	for _, v := range []string{req.Scope.Workspace, req.Scope.Sender, req.Scope.Receiver, req.Scope.SnapshotID, req.Scope.KeyID} {
		if !fullBaselineComponent(v) {
			return false
		}
	}
	_, err := snapshotstream.ChunkedBaselineSpoolBudget(req.MaxPlainBytes)
	return err == nil
}

func fullBaselineComponent(v string) bool {
	if len(v) == 0 || len(v) > 128 {
		return false
	}
	for index, c := range []byte(v) {
		alpha := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alpha && (index == 0 || (c != '.' && c != '_' && c != ':' && c != '-')) {
			return false
		}
	}
	return true
}

func approvedSourceFile(path string) (os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || path != resolved {
		return nil, ErrBaselineFence
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 100 {
		return nil, ErrBaselineFence
	}
	return info, nil
}

func baselinePrivateDirectory(dir string) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return ErrBaselineDenied
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return ErrBaselineDenied
	}
	return nil
}

// PrepareAuthorizedFullSQLiteBaseline captures one WAL-consistent native
// SQLite snapshot through the existing read-only capture implementation,
// validates it against independently approved schema, and seals to a bounded
// ciphertext-only exact-retry spool. Nothing is uploaded and no cursor is
// advanced. The returned manifest is the exact actual ciphertext readback
// result, not a receipt and not evidence that incremental capture is ready.
func PrepareAuthorizedFullSQLiteBaseline(ctx context.Context, req FullBaselineRequest, deps FullBaselineDependencies) (out PreparedFullBaseline, retErr error) {
	if !baselineRequestValid(req) || deps.Authorize == nil || deps.WithSourceFence == nil || deps.ResolveCodec == nil || deps.RecordIntent == nil || deps.RecordPrepared == nil {
		return out, ErrBaselineDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return out, err
	}
	// No source stat/open, key selection, or directory access before
	// explicit authorization of the full scope and local paths.
	if err := deps.Authorize(ctx, req); err != nil {
		return out, ErrBaselineDenied
	}
	called := false
	var callbackErr error
	fenceErr := deps.WithSourceFence(ctx, req, func(fenceCtx context.Context, recheck func(context.Context) error) error {
		if called || fenceCtx == nil || recheck == nil {
			callbackErr = ErrBaselineFence
			return callbackErr
		}
		called = true
		callbackErr = func() error {
			leaseCtx, stopLease := context.WithCancel(ctx)
			defer stopLease()
			stop := context.AfterFunc(fenceCtx, stopLease)
			defer stop()
			if err := fenceCtx.Err(); err != nil {
				return ErrBaselineFence
			}
			if err := deps.Authorize(leaseCtx, req); err != nil {
				return ErrBaselineDenied
			}
			if err := recheck(leaseCtx); err != nil {
				return ErrBaselineFence
			}
			prior, err := approvedSourceFile(req.Source)
			if err != nil {
				return err
			}
			check := func() error {
				if err := leaseCtx.Err(); err != nil {
					return err
				}
				if err := deps.Authorize(leaseCtx, req); err != nil {
					return ErrBaselineDenied
				}
				if err := recheck(leaseCtx); err != nil {
					return ErrBaselineFence
				}
				current, err := approvedSourceFile(req.Source)
				if err != nil || !os.SameFile(prior, current) {
					return ErrBaselineFence
				}
				return nil
			}
			root := filepath.Dir(req.SpoolPath)
			if err := baselinePrivateDirectory(root); err != nil {
				return err
			}
			if err := baselinePrivateDirectory(req.Scratch); err != nil {
				return err
			}
			// These directories are reserved for backup artifacts; never
			// treat the source DB itself as part of a spool or scratch dir.
			if pathWithin(req.Source, root) || pathWithin(req.Source, req.Scratch) || pathWithin(root, req.Scratch) || pathWithin(req.Scratch, root) {
				return ErrBaselineDenied
			}
			if _, err := os.Lstat(req.SpoolPath); !errors.Is(err, os.ErrNotExist) {
				return ErrBaselineExists
			}
			lock, err := lockBaselineDirectory(root)
			if err != nil {
				return err
			}
			defer lock.Close()
			if _, err := os.Lstat(req.SpoolPath); !errors.Is(err, os.ErrNotExist) {
				return ErrBaselineExists
			}
			reserve, err := snapshotstream.ChunkedBaselineSpoolBudget(req.MaxPlainBytes)
			if err != nil {
				return err
			}
			if err := baselineResourceBudget(root, req.Scratch, req.MaxPlainBytes, reserve, req.SpoolQuotaBytes, req.ScratchQuotaBytes); err != nil {
				return err
			}
			if err := check(); err != nil {
				return err
			}
			codec, err := deps.ResolveCodec(leaseCtx, req)
			if err != nil || codec == nil || codec.MaxPlainBytes() < req.MaxPlainBytes {
				return ErrBaselineDenied
			}
			if err := check(); err != nil {
				return err
			}
			_, err = withCapturedImage(leaseCtx, CaptureOptions{Source: req.Source, Scratch: req.Scratch}, req.MaxPlainBytes, func(path string) ([]byte, error) {
				if err := check(); err != nil {
					return nil, err
				}
				f, err := os.Open(path)
				if err != nil {
					return nil, ErrOfflineRestoreStructure
				}
				defer f.Close()
				info, err := f.Stat()
				if err != nil || !info.Mode().IsRegular() || info.Size() < 100 || info.Size() > req.MaxPlainBytes {
					return nil, ErrBaselineQuota
				}
				size := info.Size()
				if err := verifyChunkedSQLite(leaseCtx, path, size, req.ExpectedSchema); err != nil {
					return nil, err
				}
				scope := req.Scope
				scope.PlainBytes = size
				intent := snapshotstream.BaselineIntent{Scope: scope, Generation: req.Generation, KeyEpoch: req.KeyEpoch, GraphID: req.GraphID, PolicyEpoch: req.PolicyEpoch}
				if err := check(); err != nil {
					return nil, err
				}
				if err := deps.RecordIntent(leaseCtx, req, intent); err != nil {
					return nil, ErrBaselineDenied
				}
				if err := check(); err != nil {
					return nil, err
				}
				if err := codec.PrepareBaseline(leaseCtx, req.SpoolPath, f, intent); err != nil {
					return nil, fmt.Errorf("prepare full baseline: %w", err)
				}
				// Any failure after spool commit retains exact ciphertext
				// for independent reconcile. Never discard and reseal
				// an uncertain already-installed spool automatically.
				manifest, digest, err := snapshotstream.InspectChunkedBaseline(leaseCtx, req.SpoolPath, intent, func(_ context.Context, actual snapshotstream.BaselineIntent) error {
					if intent != actual {
						return ErrBaselineDenied
					}
					return check()
				})
				if err != nil {
					return nil, err
				}
				out = PreparedFullBaseline{Intent: intent, Manifest: manifest, ManifestSHA256: digest}
				return nil, check()
			})
			if err != nil {
				return err
			}
			// The verified tmpfs scratch has been removed before a
			// durable prepared record may permit any later delivery.
			if err := check(); err != nil {
				return err
			}
			if err := deps.RecordPrepared(leaseCtx, req, clonePreparedBaseline(out)); err != nil {
				return ErrBaselineDenied
			}
			return check()
		}()
		return callbackErr
	})
	if fenceErr != nil || callbackErr != nil || !called || out.ManifestSHA256 == "" {
		out = PreparedFullBaseline{}
		if callbackErr != nil {
			return out, callbackErr
		}
		if fenceErr != nil {
			return out, fenceErr
		}
		return out, ErrBaselineFence
	}
	return out, nil
}

func pathWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func clonePreparedBaseline(p PreparedFullBaseline) PreparedFullBaseline {
	p.Manifest.ChunkSHA256s = append([]string(nil), p.Manifest.ChunkSHA256s...)
	return p
}

// Compile-time shape used by private spool lock implementations.
type baselineDirectoryLock interface{ io.Closer }
