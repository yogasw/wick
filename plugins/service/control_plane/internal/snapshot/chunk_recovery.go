package snapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// DetachedChunkRecoveryRequest selects a newly named directory in an
// independently approved dedicated recovery root. This API cannot replace
// an existing directory or live DB, or start/stop services. Callers must
// authorize the actual root as detached from live Wick state.
type DetachedChunkRecoveryRequest struct {
	Restore         snapshotstream.ChunkRestoreRequest
	TargetDirectory string
	ExpectedSchema  string
}

type DetachedChunkRecoveryAuthority func(context.Context, DetachedChunkRecoveryRequest, string) error

// DetachedChunkCheckpoint records the verified artifact and exact immutable
// encrypted backup it was recovered from. It is a local acceptance result,
// NOT an authority-issued live migration or a global sync checkpoint.
type DetachedChunkCheckpoint struct {
	Format         string                        `json:"format"`
	ManifestSHA256 string                        `json:"manifest_sha256"`
	Intent         snapshotstream.BaselineIntent `json:"intent"`
	ExpectedSchema string                        `json:"schema_sha256"`
	PlainSHA256    string                        `json:"plain_sha256"`
	CipherSHA256   string                        `json:"cipher_sha256"`
}

// InstallDetachedChunkedSQLite builds a fully verified recovery artifact and
// local checkpoint inside a private temporary directory, verifies the copied
// database again, then atomically publishes the complete directory under an
// exclusive new name. Failure removes this operation's staging artifacts and
// any newly published directory, never a pre-existing target. The only
// plaintext persistent write is the specifically approved recovery root.
// Live database replacement or advancement of a Wick cursor is outside this
// function and requires a separate protocol.
func InstallDetachedChunkedSQLite(ctx context.Context, codec *snapshotstream.Codec, req DetachedChunkRecoveryRequest,
	manifest snapshotstream.ChunkManifest, receipt *snapshotstream.ChunkReceipt, key *ecdsa.PublicKey,
	now func() time.Time, authorize DetachedChunkRecoveryAuthority, open snapshotstream.OpenImmutableChunk) (out DetachedChunkCheckpoint, retErr error) {
	if authorize == nil || !offlineDigestValid(req.ExpectedSchema) || req.Restore.Intent.Scope.Dataset != "all" {
		return out, ErrOfflineRestoreDenied
	}
	root, err := newRecoveryRoot(req.TargetDirectory)
	if err != nil {
		return out, err
	}
	var published os.FileInfo
	var stagedPlainHash string
	// Roll back even if the outer native plaintext/ciphertext staging
	// cleanup encounters an error after the detached directory was renamed.
	defer func() {
		if retErr != nil {
			out = DetachedChunkCheckpoint{}
			if published != nil {
				retErr = errors.Join(retErr, removeOwnRecovery(req.TargetDirectory, root, published))
			}
		}
	}()
	err = codec.WithVerifiedChunkedRestore(ctx, req.Restore, manifest, receipt, key, now,
		func(ctx context.Context, _ snapshotstream.ChunkRestoreRequest, digest string) error {
			return authorize(ctx, req, digest)
		}, open,
		func(ctx context.Context, path string) error {
			if err := verifyChunkedSQLite(ctx, path, req.Restore.Intent.Scope.PlainBytes, req.ExpectedSchema); err != nil {
				return err
			}
			var err error
			stagedPlainHash, err = readRecoveryDigest(ctx, path, req.Restore.Intent.Scope.PlainBytes)
			return err
		},
		func(ctx context.Context, path, digest string, reauthorize func() error) (retErr error) {
			if _, err := newRecoveryRoot(req.TargetDirectory); err != nil {
				return err
			}
			if err := reauthorize(); err != nil {
				return ErrOfflineRestoreDenied
			}
			stage, err := os.MkdirTemp(root, ".wick-detached-recovery-")
			if err != nil {
				return ErrOfflineRestoreDestination
			}
			moved := false
			defer func() {
				// Do not touch the old staging name once it was renamed.
				if !moved {
					retErr = errors.Join(retErr, os.RemoveAll(stage))
				}
			}()
			dbPath := filepath.Join(stage, "snapshot.sqlite")
			plainSHA, err := copyVerifiedRecovery(ctx, path, dbPath, req.Restore.Intent.Scope.PlainBytes)
			if err != nil {
				return err
			}
			if plainSHA != stagedPlainHash {
				return ErrOfflineRestoreStructure
			}
			checkpoint := DetachedChunkCheckpoint{
				Format: "wick-detached-chunk-checkpoint-v1", ManifestSHA256: digest, Intent: req.Restore.Intent,
				ExpectedSchema: req.ExpectedSchema, PlainSHA256: plainSHA, CipherSHA256: manifest.CipherSHA256,
			}
			raw, err := json.Marshal(checkpoint)
			if err != nil {
				return err
			}
			cp, err := os.OpenFile(filepath.Join(stage, "checkpoint.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return ErrOfflineRestoreDestination
			}
			_, writeErr := cp.Write(append(raw, '\n'))
			if err := errors.Join(writeErr, cp.Sync(), cp.Close()); err != nil {
				return ErrOfflineRestoreDestination
			}
			if err := VerifyDetachedChunkRecovery(ctx, stage, checkpoint); err != nil {
				return err
			}
			if err := syncRecoveryDir(stage); err != nil {
				return err
			}
			info, err := os.Lstat(stage)
			if err != nil || !info.IsDir() {
				return ErrOfflineRestoreDestination
			}
			if _, err := newRecoveryRoot(req.TargetDirectory); err != nil {
				return err
			}
			// No remotely checked policy can provide distributed atomicity
			// with a local rename. Recheck immediately before, and once after.
			if err := reauthorize(); err != nil {
				return ErrOfflineRestoreDenied
			}
			if err := renameRecoveryExclusive(stage, req.TargetDirectory); err != nil {
				return ErrOfflineRestoreDestination
			}
			moved = true
			published = info
			if err := syncRecoveryDir(root); err != nil {
				return err
			}
			if err := reauthorize(); err != nil {
				return ErrOfflineRestoreDenied
			}
			out = checkpoint
			return nil
		})
	if err != nil {
		return out, err
	}
	return out, nil
}

func newRecoveryRoot(target string) (string, error) {
	root := filepath.Dir(target)
	if !filepath.IsAbs(target) || filepath.Clean(target) != target || root == target ||
		strings.HasPrefix(filepath.Base(target), ".") {
		return "", ErrOfflineRestoreDestination
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return "", ErrOfflineRestoreDestination
	}
	st, err := os.Lstat(root)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return "", ErrOfflineRestoreDestination
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return "", ErrOfflineRestoreDestination
	}
	return root, nil
}

func syncRecoveryDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return ErrOfflineRestoreDestination
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return ErrOfflineRestoreDestination
	}
	return nil
}

func removeOwnRecovery(path, root string, expected os.FileInfo) error {
	current, err := os.Lstat(path)
	if err != nil || !current.IsDir() || !os.SameFile(expected, current) {
		return ErrOfflineRestoreDestination
	}
	if err := os.RemoveAll(path); err != nil {
		return ErrOfflineRestoreDestination
	}
	return syncRecoveryDir(root)
}

type ctxRecoveryReader struct {
	ctx context.Context
	src io.Reader
}

func (r ctxRecoveryReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

func copyVerifiedRecovery(ctx context.Context, from, to string, size int64) (string, error) {
	prior, err := os.Lstat(from)
	if err != nil || !prior.Mode().IsRegular() || prior.Mode().Perm() != 0600 || prior.Size() != size {
		return "", ErrOfflineRestoreStructure
	}
	f, err := os.Open(from)
	if err != nil {
		return "", ErrOfflineRestoreStructure
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(prior, info) {
		return "", ErrOfflineRestoreStructure
	}
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", ErrOfflineRestoreDestination
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(ctxRecoveryReader{ctx, f}, size+1))
	if err := errors.Join(copyErr, dst.Sync(), dst.Close()); err != nil || n != size {
		return "", ErrOfflineRestoreDestination
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyDetachedChunkRecovery rechecks an installed detached artifact against
// independently retained acceptance metadata (the trusted return value of
// InstallDetachedChunkedSQLite). Never derive expected from the checkpoint
// file itself; an attacker able to rewrite both files could fake a digest.
// Verification checks exact checkpoint, private fixed files, plaintext hash,
// schema, integrity, and foreign keys. It grants no live activation.
func VerifyDetachedChunkRecovery(ctx context.Context, target string, expected DetachedChunkCheckpoint) error {
	if !filepath.IsAbs(target) || filepath.Clean(target) != target ||
		expected.Format != "wick-detached-chunk-checkpoint-v1" || expected.Intent.Scope.Dataset != "all" ||
		expected.Intent.Scope.PlainBytes <= 0 || !offlineDigestValid(expected.ManifestSHA256) ||
		!offlineDigestValid(expected.ExpectedSchema) || !offlineDigestValid(expected.PlainSHA256) ||
		!offlineDigestValid(expected.CipherSHA256) {
		return ErrOfflineRestoreDenied
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil || resolved != target {
		return ErrOfflineRestoreDestination
	}
	st, err := os.Lstat(target)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return ErrOfflineRestoreDestination
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 2 || entries[0].Name() != "checkpoint.json" || entries[1].Name() != "snapshot.sqlite" {
		return ErrOfflineRestoreStructure
	}
	raw, err := json.Marshal(expected)
	if err != nil {
		return ErrOfflineRestoreStructure
	}
	want := append(raw, '\n')
	cp, err := openRecoveryPrivate(filepath.Join(target, "checkpoint.json"), int64(len(want)))
	if err != nil {
		return err
	}
	got, err := io.ReadAll(io.LimitReader(cp, int64(len(want))+1))
	if err = errors.Join(err, cp.Close()); err != nil || !bytes.Equal(got, want) {
		return ErrOfflineRestoreStructure
	}
	dbPath := filepath.Join(target, "snapshot.sqlite")
	gotHash, err := readRecoveryDigest(ctx, dbPath, expected.Intent.Scope.PlainBytes)
	if err != nil || gotHash != expected.PlainSHA256 {
		return ErrOfflineRestoreStructure
	}
	return verifyChunkedSQLite(ctx, dbPath, expected.Intent.Scope.PlainBytes, expected.ExpectedSchema)
}

func openRecoveryPrivate(path string, size int64) (*os.File, error) {
	prior, err := os.Lstat(path)
	if err != nil || !prior.Mode().IsRegular() || prior.Mode().Perm() != 0600 || prior.Size() != size {
		return nil, ErrOfflineRestoreStructure
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrOfflineRestoreStructure
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(prior, info) {
		f.Close()
		return nil, ErrOfflineRestoreStructure
	}
	return f, nil
}

func readRecoveryDigest(ctx context.Context, path string, size int64) (string, error) {
	f, err := openRecoveryPrivate(path, size)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(ctxRecoveryReader{ctx, f}, size+1))
	if err = errors.Join(err, f.Close()); err != nil || n != size {
		return "", ErrOfflineRestoreStructure
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
