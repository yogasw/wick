package snapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/binary"
	"io"
	"os"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// CheckChunkedSQLiteRestore authenticates and validates a full native SQLite
// image without changing the live database or advancing a checkpoint. The
// expected schema digest is independently approved against a trusted catalog,
// not supplied by the remote image. No staging path is returned.
func CheckChunkedSQLiteRestore(ctx context.Context, codec *snapshotstream.Codec, req snapshotstream.ChunkRestoreRequest,
	manifest snapshotstream.ChunkManifest, receipt *snapshotstream.ChunkReceipt, key *ecdsa.PublicKey,
	now func() time.Time, expectedSchema string, authorize snapshotstream.ChunkRestoreAuthority, open snapshotstream.OpenImmutableChunk) error {
	if !offlineDigestValid(expectedSchema) || req.Intent.Scope.Dataset != "all" {
		return ErrOfflineRestoreDenied
	}
	return codec.CheckChunkedRestore(ctx, req, manifest, receipt, key, now, authorize, open, func(ctx context.Context, path string) error {
		return verifyChunkedSQLite(ctx, path, req.Intent.Scope.PlainBytes, expectedSchema)
	})
}

func verifyChunkedSQLite(ctx context.Context, path string, plainBytes int64, expectedSchema string) error {
	// SQLite's immutable read can ignore trailing bytes; explicitly
	// require an entire consistent file image from the captured DB.
	f, err := os.Open(path)
	if err != nil {
		return ErrOfflineRestoreStructure
	}
	var header [100]byte
	_, err = io.ReadFull(f, header[:])
	st, statErr := f.Stat()
	closeErr := f.Close()
	if err != nil || statErr != nil || closeErr != nil || !bytes.HasPrefix(header[:], sqliteHeader) ||
		!st.Mode().IsRegular() || st.Size() != plainBytes {
		return ErrOfflineRestoreStructure
	}
	size := int64(binary.BigEndian.Uint16(header[16:18]))
	if size == 1 {
		size = 65536
	}
	pages := int64(binary.BigEndian.Uint32(header[28:32]))
	if size < 512 || size > 65536 || size&(size-1) != 0 || pages <= 0 ||
		st.Size()%size != 0 || pages != st.Size()/size ||
		!bytes.Equal(header[24:28], header[92:96]) {
		return ErrOfflineRestoreStructure
	}
	return verifyOfflineSQLite(ctx, path, expectedSchema)
}

// WithVerifiedJoinSQLite authenticates the immutable source backup and
// validates its complete captured schema and integrity under a separate
// exact recipient restore permit. The synchronous consumer has no right to
// overwrite the active Wick database. It may return a portable projection
// or an independently approved transactional import result.
func WithVerifiedJoinSQLite(ctx context.Context, codec *snapshotstream.Codec, req snapshotstream.ChunkRestoreRequest,
	manifest snapshotstream.ChunkManifest, receipt *snapshotstream.ChunkReceipt, key *ecdsa.PublicKey,
	now func() time.Time, expectedSchema, receiptDigest string, authorize snapshotstream.ChunkRestoreAuthority, open snapshotstream.OpenImmutableChunk,
	use func(context.Context, string, string, func() error) error) error {
	if !offlineDigestValid(expectedSchema) || !offlineDigestValid(receiptDigest) || req.Intent.Scope.Dataset != "all" || use == nil {
		return ErrOfflineRestoreDenied
	}
	return codec.WithVerifiedJoinChunkedRestore(ctx, req, manifest, receipt, key, now, receiptDigest, authorize, open, func(ctx context.Context, path string) error {
		return verifyChunkedSQLite(ctx, path, req.Intent.Scope.PlainBytes, expectedSchema)
	}, use)
}

// VerifyDetachedSQLiteImage checks the full detached image and approved
// schema; it grants no source or storage authorization.
func VerifyDetachedSQLiteImage(ctx context.Context, path string, plainBytes int64, expectedSchema string) error {
	if !offlineDigestValid(expectedSchema) {
		return ErrOfflineRestoreDenied
	}
	return verifyChunkedSQLite(ctx, path, plainBytes, expectedSchema)
}
