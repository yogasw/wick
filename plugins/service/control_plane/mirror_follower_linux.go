//go:build linux && !android

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/pkg/sqlitelifecycle"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

// Mirror follower: a read-only mirror (single writer = source) applies the
// source's sealed physical deltas in receipt order on top of its restored
// baseline, so it stays equal to the source between rebaselines. A new
// rebaseline switches the mirror to the new baseline lineage.

// mirrorHead is the mirror's applied position in the source chain.
type mirrorHead struct {
	Lineage       string // root receipt of the baseline lineage
	Generation    uint64 // 1 = baseline, then one per applied delta
	ReceiptSHA256 string // receipt of the last applied step
	Image         sqlitepages.Image
}

// mirrorDelta is one sealed delta with its verified receipt and delta key.
type mirrorDelta struct {
	Sealed        *os.File
	Identity      sqlitepages.CipherIdentity
	Scope         sqlitepages.DeltaScope
	ReceiptSHA256 string
	Key           []byte
}

// Reason codes surfaced in the node status line / Gate.
var (
	errMirrorLineage  = errors.New("mirror_delta_other_lineage")
	errMirrorOrder    = errors.New("mirror_delta_out_of_order")
	errMirrorReceipt  = errors.New("mirror_delta_receipt_invalid")
	errMirrorReplay   = errors.New("mirror_delta_replay_failed")
	errMirrorFence    = errors.New("mirror_write_fence_unavailable")
	errMirrorBaseline = errors.New("mirror_baseline_invalid")
)

// mirrorBaselineHead starts (or switches) the lineage after a verified
// baseline restore into path.
func mirrorBaselineHead(ctx context.Context, path, rootReceipt string, max int64) (mirrorHead, error) {
	if !recoveryFingerprint.MatchString(rootReceipt) {
		return mirrorHead{}, errMirrorBaseline
	}
	img, e := mirrorImage(ctx, path, 1, max)
	if e != nil {
		return mirrorHead{}, errMirrorBaseline
	}
	return mirrorHead{Lineage: rootReceipt, Generation: 1, ReceiptSHA256: rootReceipt, Image: img}, nil
}

func mirrorImage(ctx context.Context, path string, generation uint64, max int64) (sqlitepages.Image, error) {
	f, e := os.Open(path)
	if e != nil {
		return sqlitepages.Image{}, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return sqlitepages.Image{}, e
	}
	idx, e := sqlitepages.Index(ctx, f, st.Size(), max, generation)
	return idx.Image, e
}

type mirrorFence func(ctx context.Context, path string, swap func() error) error

// coreReplacementFence swaps the mirror DB file under the core write fence
// (pkg/sqlitelifecycle): no core writer holds the database during the swap.
func coreReplacementFence(ctx context.Context, path string, swap func() error) error {
	lease, e := sqlitelifecycle.AcquireReplacement(ctx, path)
	if e != nil || lease == nil {
		return errMirrorFence
	}
	defer lease.Close()
	if lease.Recheck(ctx) != nil {
		return errMirrorFence
	}
	return swap()
}

// applyMirrorDelta verifies chain position, replays the delta onto the current
// mirror image into a private temp file, then atomically replaces the mirror
// under the write fence. It returns the new applied head.
func applyMirrorDelta(ctx context.Context, path string, head mirrorHead, d mirrorDelta,
	authorize func(context.Context, sqlitepages.DeltaScope, sqlitepages.CipherIdentity) error, fence mirrorFence, max, budget int64) (mirrorHead, error) {
	if d.Scope.RootReceiptSHA256 != head.Lineage {
		return head, errMirrorLineage
	}
	if d.Scope.Generation != head.Generation+1 || d.Scope.PreviousReceiptSHA256 != head.ReceiptSHA256 {
		return head, errMirrorOrder
	}
	if !recoveryFingerprint.MatchString(d.ReceiptSHA256) || d.ReceiptSHA256 == head.ReceiptSHA256 {
		return head, errMirrorReceipt
	}
	if fence == nil || authorize == nil {
		return head, errMirrorFence
	}
	base, e := os.Open(path)
	if e != nil {
		return head, errMirrorReplay
	}
	defer base.Close()
	out, e := os.CreateTemp(filepath.Dir(path), ".mirror-delta-")
	if e != nil {
		return head, errMirrorReplay
	}
	tmp := out.Name()
	defer os.Remove(tmp)
	defer out.Close()
	if e = out.Chmod(0600); e != nil {
		return head, errMirrorReplay
	}
	if e = sqlitepages.ReplaySealedDelta(ctx, d.Sealed, d.Identity, authorize, d.Key, d.Scope, base, head.Image, out, max, budget); e != nil {
		return head, errMirrorReplay
	}
	if e = out.Sync(); e != nil {
		return head, errMirrorReplay
	}
	img, e := mirrorImage(ctx, tmp, d.Scope.Generation, max)
	if e != nil {
		return head, errMirrorReplay
	}
	if e = fence(ctx, path, func() error { return os.Rename(tmp, path) }); e != nil {
		return head, e
	}
	return mirrorHead{Lineage: head.Lineage, Generation: d.Scope.Generation, ReceiptSHA256: d.ReceiptSHA256, Image: img}, nil
}

var (
	errMirrorSource = errors.New("mirror_source_unavailable")
	errMirrorKey    = errors.New("mirror_delta_key_unavailable")
)

// mirrorSource is the source chain as an approved mirror sees it
// (nodeclient.NewPhysicalDeltaMirror: next/read only, receipt verified on Read).
type mirrorSource interface {
	Next(context.Context, sqlitepages.DeltaScope, uint64) (*nodeclient.PhysicalDelivery, error)
	Read(context.Context, nodeclient.PhysicalDelivery) ([]byte, error)
}

// mirrorFollower pulls the source's next verified delta, opens its key with the
// in-memory workspace key (workspace-delta envelope) and applies it under the
// core write fence. Read-only: the fenced image swap is its only local write.
type mirrorFollower struct {
	Path, Scratch string
	Chain         sqlitepages.DeltaScope // source chain key scope; receipts come from head
	Source        mirrorSource
	Decode        func([]byte) (sqlitepages.DeltaScope, sqlitepages.CipherIdentity, error)
	Key           func(context.Context, sqlitepages.DeltaScope) ([]byte, error)
	Authorize     func(context.Context, sqlitepages.DeltaScope, sqlitepages.CipherIdentity) error
	Fence         mirrorFence
	Max, Budget   int64
}

// Step applies at most one delta; applied=false with nil error means caught up.
func (f mirrorFollower) Step(ctx context.Context, head mirrorHead) (mirrorHead, bool, error) {
	chain := f.Chain
	chain.RootReceiptSHA256, chain.PreviousReceiptSHA256, chain.Generation = head.Lineage, head.ReceiptSHA256, head.Generation
	next, err := f.Source.Next(ctx, chain, head.Generation+1)
	if err != nil {
		return head, false, errMirrorSource
	}
	if next == nil {
		return head, false, nil
	}
	scope, identity, err := f.Decode([]byte(next.Manifest))
	if err != nil {
		return head, false, errMirrorReceipt
	}
	body, err := f.Source.Read(ctx, *next)
	if err != nil {
		return head, false, errMirrorSource
	}
	key, err := f.Key(ctx, scope)
	if err != nil {
		return head, false, errMirrorKey
	}
	defer clear(key)
	sealed, err := os.CreateTemp(f.Scratch, ".mirror-delta-")
	if err != nil {
		return head, false, errMirrorReplay
	}
	defer os.Remove(sealed.Name())
	defer sealed.Close()
	if _, err = sealed.Write(body); err != nil {
		return head, false, errMirrorReplay
	}
	if _, err = sealed.Seek(0, 0); err != nil {
		return head, false, errMirrorReplay
	}
	d := mirrorDelta{Sealed: sealed, Identity: identity, Scope: scope, ReceiptSHA256: provisioningHash(next.Receipt), Key: key}
	h, err := applyMirrorDelta(ctx, f.Path, head, d, f.Authorize, f.Fence, f.Max, f.Budget)
	return h, err == nil, err
}
