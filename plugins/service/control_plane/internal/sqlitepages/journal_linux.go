//go:build linux && !android

package sqlitepages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

var ErrJournal = errors.New("physical delta journal requires reconciliation")
var ErrNoPending = errors.New("no pending physical delta")

// ReceiptVerifier verifies the independently trusted private authority receipt.
type ReceiptVerifier func(context.Context, DeltaScope, Image, CipherIdentity, []byte) error

type checkpointRecord struct {
	Scope         DeltaScope
	Image         Image
	Identity      CipherIdentity
	Receipt       []byte
	ReceiptDigest string
	Index         []byte
}
type PendingDelta struct {
	Scope    DeltaScope
	Target   Image
	Identity CipherIdentity
}
type pendingRecord struct {
	PendingDelta
	Index []byte
}

// Journal stores only ciphertext chunks, encrypted index and receipt-bound
// metadata, outside the source DB. No production authorization or transport
// is implied. A caller must use an independently approved private directory.
type Journal struct{ Dir string }

func (j Journal) lock() (*os.File, error) {
	if !filepath.IsAbs(j.Dir) || filepath.Clean(j.Dir) != j.Dir {
		return nil, ErrJournal
	}
	dir, err := os.Lstat(j.Dir)
	if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 || !ownedByCaller(dir) {
		return nil, ErrJournal
	}
	if p, err := filepath.EvalSymlinks(j.Dir); err != nil || p != j.Dir {
		return nil, ErrJournal
	}
	f, err := os.OpenFile(filepath.Join(j.Dir, "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, ErrJournal
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || !ownedByCaller(st) {
		f.Close()
		return nil, ErrJournal
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrJournal
	}
	return f, nil
}
func readProtected(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s, err := f.Stat()
	if err != nil || !s.Mode().IsRegular() || s.Mode().Perm() != 0600 || !ownedByCaller(s) || s.Size() < 1 || s.Size() > max {
		return nil, ErrJournal
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) != s.Size() {
		return nil, ErrJournal
	}
	return b, nil
}
func readRecord(path string, out any) error {
	// Worst-case checkpoint index: 32 MiB for 512 MiB at 512-byte pages,
	// plus base64/metadata. Typical Kilo 4 KiB pages are much smaller.
	raw, err := readProtected(path, 48<<20)
	if err != nil {
		return err
	}
	if json.Unmarshal(raw, out) != nil {
		return ErrJournal
	}
	canonical, err := json.Marshal(out)
	if err != nil || !bytes.Equal(raw, canonical) {
		return ErrJournal
	}
	return nil
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func writeRecord(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
func replaceCheckpoint(dir string, c checkpointRecord) error {
	staging, err := os.MkdirTemp(dir, ".checkpoint-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	path := filepath.Join(staging, "record")
	if err = writeRecord(path, c); err != nil {
		return err
	}
	if err = os.Rename(path, filepath.Join(dir, "checkpoint.json")); err != nil {
		return err
	}
	return syncDir(dir)
}
func receiptHash(r []byte) string { h := sha256.Sum256(r); return hex.EncodeToString(h[:]) }
func indexScope(c checkpointRecord) DeltaScope {
	s := c.Scope
	s.PreviousReceiptSHA256 = c.ReceiptDigest
	return s
}
func (j Journal) checkpoint(ctx context.Context, key []byte, max int64, verify ReceiptVerifier) (checkpointRecord, PageIndex, error) {
	var c checkpointRecord
	if verify == nil || readRecord(filepath.Join(j.Dir, "checkpoint.json"), &c) != nil || len(c.Receipt) < 1 || len(c.Receipt) > 8192 || receiptHash(c.Receipt) != c.ReceiptDigest ||
		verify(ctx, c.Scope, c.Image, c.Identity, c.Receipt) != nil {
		return c, PageIndex{}, ErrJournal
	}
	i, err := OpenCheckpointIndex(key, indexScope(c), c.Index, c.Image, max)
	if err != nil {
		return c, PageIndex{}, ErrJournal
	}
	return c, i, nil
}

// Initialize seeds a chain only from an independently validated exact initial
// receipt and page index. Existing state is never overwritten or recreated.
func (j Journal) Initialize(ctx context.Context, key []byte, scope DeltaScope, index PageIndex, identity CipherIdentity, receipt []byte, max int64, verify ReceiptVerifier) error {
	l, err := j.lock()
	if err != nil {
		return err
	}
	defer l.Close()
	for _, name := range []string{"checkpoint.json", "pending"} {
		if _, err := os.Lstat(filepath.Join(j.Dir, name)); !os.IsNotExist(err) {
			return ErrJournal
		}
	}
	h := receiptHash(receipt)
	if verify == nil || scope.Generation != 1 || index.Generation != 1 || scope.RootReceiptSHA256 != h || scope.PreviousReceiptSHA256 != h || len(receipt) < 1 || len(receipt) > 8192 ||
		verify(ctx, scope, index.Image, identity, receipt) != nil {
		return ErrJournal
	}
	sealed, err := SealCheckpointIndex(key, scope, index, max)
	if err != nil {
		return err
	}
	return replaceCheckpoint(j.Dir, checkpointRecord{Scope: scope, Image: index.Image, Identity: identity, Receipt: bytes.Clone(receipt), ReceiptDigest: h, Index: sealed})
}
func (j Journal) loadPending() (pendingRecord, error) {
	var p pendingRecord
	dir := filepath.Join(j.Dir, "pending")
	st, err := os.Lstat(dir)
	if err != nil {
		return p, err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 || !ownedByCaller(st) {
		return p, ErrJournal
	}
	if err = readRecord(filepath.Join(dir, "record.json"), &p); err != nil {
		return p, ErrJournal
	}
	f, err := os.OpenFile(filepath.Join(dir, "delta.enc"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return p, ErrJournal
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != p.Identity.Bytes || info.Size() < 1 || info.Size() > 550<<20 {
		return p, ErrJournal
	}
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err != nil || n != p.Identity.Bytes || !bytes.Equal(sum.Sum(nil), p.Identity.SHA[:]) {
		return p, ErrJournal
	}
	return p, nil
}
func pendingScope(c checkpointRecord) DeltaScope {
	s := c.Scope
	s.Generation++
	s.PreviousReceiptSHA256 = c.ReceiptDigest
	return s
}
func (j Journal) prunePending() error {
	dir := filepath.Join(j.Dir, "pending")
	names, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(names) != 2 {
		return ErrJournal
	}
	for _, n := range names {
		if n.Name() != "record.json" && n.Name() != "delta.enc" {
			return ErrJournal
		}
	}
	// Move the whole committed directory aside before deletion; a crash
	// during cleanup cannot leave a partial pending record at the live path.
	prune, err := os.MkdirTemp(j.Dir, ".ack-clean-")
	if err != nil {
		return err
	}
	if err = os.Rename(dir, filepath.Join(prune, "committed")); err != nil {
		return err
	}
	if err = syncDir(j.Dir); err != nil {
		return err
	}
	return os.RemoveAll(prune)
}

// Prepare reconciles an existing pending spool before touching a new target.
// The target may be nil on exact retry. New checkpoint is never committed here.
func (j Journal) Prepare(ctx context.Context, key []byte, target io.ReaderAt, size, max, budget int64, verify ReceiptVerifier) (PendingDelta, error) {
	l, err := j.lock()
	if err != nil {
		return PendingDelta{}, err
	}
	defer l.Close()
	c, base, err := j.checkpoint(ctx, key, max, verify)
	if err != nil {
		return PendingDelta{}, err
	}
	p, err := j.loadPending()
	if err == nil {
		if p.Scope == pendingScope(c) {
			if _, err = OpenCheckpointIndex(key, p.Scope, p.Index, p.Target, max); err != nil {
				return PendingDelta{}, ErrJournal
			}
			return p.PendingDelta, nil
		}
		// Crash after durable acknowledgement but before prune.
		if p.Scope == c.Scope && p.Target == c.Image && p.Identity == c.Identity {
			if err = j.prunePending(); err != nil {
				return PendingDelta{}, ErrJournal
			}
		} else {
			return PendingDelta{}, ErrJournal
		}
	} else if !os.IsNotExist(err) {
		return PendingDelta{}, err
	}
	if target == nil {
		return PendingDelta{}, ErrNoPending
	}
	scope := pendingScope(c)
	staging, err := os.MkdirTemp(j.Dir, ".pending-")
	if err != nil {
		return PendingDelta{}, err
	}
	defer os.RemoveAll(staging)
	f, err := os.OpenFile(filepath.Join(staging, "delta.enc"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return PendingDelta{}, err
	}
	ident, m, next, err := SealIndexedDelta(ctx, f, key, scope, base, c.Image, target, size, max, budget)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return PendingDelta{}, err
	}
	sealed, err := SealCheckpointIndex(key, scope, next, max)
	if err != nil {
		return PendingDelta{}, err
	}
	p = pendingRecord{PendingDelta: PendingDelta{Scope: scope, Target: m.Target, Identity: ident}, Index: sealed}
	if err = writeRecord(filepath.Join(staging, "record.json"), p); err != nil {
		return PendingDelta{}, err
	}
	if err = syncDir(staging); err != nil {
		return PendingDelta{}, err
	}
	if err = os.Rename(staging, filepath.Join(j.Dir, "pending")); err != nil {
		return PendingDelta{}, err
	}
	if err = syncDir(j.Dir); err != nil {
		return PendingDelta{}, err
	}
	return p.PendingDelta, nil
}

// Acknowledge advances the encrypted index only after the independently
// verified exact receipt. Duplicate acknowledgement is idempotent.
func (j Journal) Acknowledge(ctx context.Context, key []byte, pending PendingDelta, receipt []byte, max int64, verify ReceiptVerifier) error {
	l, err := j.lock()
	if err != nil {
		return err
	}
	defer l.Close()
	c, _, err := j.checkpoint(ctx, key, max, verify)
	if err != nil {
		return err
	}
	if c.Scope == pending.Scope && c.Image == pending.Target && c.Identity == pending.Identity && bytes.Equal(c.Receipt, receipt) {
		// A crash after replacement can still leave the prior spool. Only
		// prune it if its exact identity equals this committed receipt.
		p, err := j.loadPending()
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || p.PendingDelta != pending {
			return ErrJournal
		}
		return j.prunePending()
	}
	p, err := j.loadPending()
	if err != nil || p.PendingDelta != pending || p.Scope != pendingScope(c) || len(receipt) < 1 || len(receipt) > 8192 ||
		verify(ctx, p.Scope, p.Target, p.Identity, receipt) != nil {
		return ErrJournal
	}
	next, err := OpenCheckpointIndex(key, p.Scope, p.Index, p.Target, max)
	if err != nil {
		return ErrJournal
	}
	nextC := checkpointRecord{Scope: p.Scope, Image: p.Target, Identity: p.Identity, Receipt: bytes.Clone(receipt), ReceiptDigest: receiptHash(receipt)}
	if nextC.ReceiptDigest == c.ReceiptDigest {
		return ErrJournal
	}
	nextC.Index, err = SealCheckpointIndex(key, indexScope(nextC), next, max)
	if err != nil {
		return fmt.Errorf("%w: index", ErrJournal)
	}
	if err = replaceCheckpoint(j.Dir, nextC); err != nil {
		return err
	}
	return j.prunePending()
}

// OpenPending returns the immutable ciphertext file after checking that the
// pending record and exact file still match. The caller owns the file handle
// and must retain the independent single-runner lease through publication.
func (j Journal) OpenPending(want PendingDelta) (*os.File, error) {
	l, err := j.lock()
	if err != nil {
		return nil, err
	}
	defer l.Close()
	p, err := j.loadPending()
	if err != nil || p.PendingDelta != want {
		return nil, ErrJournal
	}
	f, err := os.OpenFile(filepath.Join(j.Dir, "pending", "delta.enc"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ErrJournal
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedByCaller(info) || info.Size() != want.Identity.Bytes {
		f.Close()
		return nil, ErrJournal
	}
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err != nil || n != want.Identity.Bytes || !bytes.Equal(sum.Sum(nil), want.Identity.SHA[:]) {
		f.Close()
		return nil, ErrJournal
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, ErrJournal
	}
	return f, nil
}

// CheckpointStatus verifies existing index and optional pending bytes without
// changing the committed cursor or pruning the retained ciphertext.
type CheckpointStatus struct {
	Scope         DeltaScope
	ReceiptSHA256 string
	Pending       *PendingDelta
}

func (j Journal) Inspect(ctx context.Context, key []byte, max int64, verify ReceiptVerifier) (CheckpointStatus, error) {
	l, err := j.lock()
	if err != nil {
		return CheckpointStatus{}, err
	}
	defer l.Close()
	c, _, err := j.checkpoint(ctx, key, max, verify)
	if err != nil {
		return CheckpointStatus{}, err
	}
	status := CheckpointStatus{Scope: c.Scope, ReceiptSHA256: c.ReceiptDigest}
	p, err := j.loadPending()
	if os.IsNotExist(err) {
		return status, nil
	}
	if err != nil {
		return CheckpointStatus{}, err
	}
	if p.Scope == c.Scope && p.Target == c.Image && p.Identity == c.Identity {
		return status, nil
	}
	if p.Scope != pendingScope(c) {
		return CheckpointStatus{}, ErrJournal
	}
	if _, err = OpenCheckpointIndex(key, p.Scope, p.Index, p.Target, max); err != nil {
		return CheckpointStatus{}, err
	}
	status.Pending = &p.PendingDelta
	return status, nil
}
