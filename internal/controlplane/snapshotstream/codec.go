// Package snapshotstream seals database snapshots without holding a full file
// in memory. A successful decode returns only a private staging artifact.
package snapshotstream

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"

	"github.com/tink-crypto/tink-go/v2/keyset"
	"github.com/tink-crypto/tink-go/v2/streamingaead"
	"github.com/tink-crypto/tink-go/v2/streamingaead/aesgcmhkdf"
	"github.com/tink-crypto/tink-go/v2/tink"
)

const MaxSnapshotBytes int64 = 8 << 30

// Format identifies the suite that must be recorded in a trusted manifest.
const Format = "wick/snapshot-stream/v2-aes256-gcm-hkdf-sha256-4k"

var component = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// Scope must come from authenticated manifest data and trusted local identity.
// In particular, receiver must be the local authorized node, not an unchecked
// value read from remote object metadata. Use a new snapshot ID for every seal.
type Scope struct {
	Workspace  string
	Sender     string
	Receiver   string
	SnapshotID string
	Dataset    string
	KeyID      string
	PlainBytes int64
}

type Codec struct {
	aead tink.StreamingAEAD
	max  int64
}

// NewKeyset generates a keyset dedicated to a snapshot dataset. Callers keep it
// separate from credential-store keys and manage wrapping and rotation.
func NewKeyset() (*keyset.Handle, error) {
	return keyset.NewHandle(streamingaead.AES256GCMHKDF4KBKeyTemplate())
}

func New(handle *keyset.Handle, maxBytes int64) (*Codec, error) {
	if handle == nil || maxBytes <= 0 || maxBytes > MaxSnapshotBytes {
		return nil, errors.New("invalid snapshot keyset or byte limit")
	}
	if err := validateKeyset(handle); err != nil {
		return nil, err
	}
	primitive, err := streamingaead.New(handle)
	if err != nil {
		return nil, fmt.Errorf("initialize snapshot Streaming AEAD: %w", err)
	}
	return &Codec{aead: primitive, max: maxBytes}, nil
}

// Validate every enabled key, not just the primary: Tink will try all
// enabled keys when decrypting. Do not permit a weaker legacy fallback.
func validateKeyset(handle *keyset.Handle) error {
	for i := 0; i < handle.Len(); i++ {
		entry, err := handle.Entry(i)
		if err != nil {
			return errors.New("invalid snapshot keyset entry")
		}
		if entry.KeyStatus() != keyset.Enabled {
			continue
		}
		p, ok := entry.Key().Parameters().(*aesgcmhkdf.Parameters)
		if !ok || p.KeySizeInBytes() != 32 || p.DerivedKeySizeInBytes() != 32 ||
			p.HKDFHashType() != aesgcmhkdf.SHA256 || p.SegmentSizeInBytes() != 4096 {
			return errors.New("snapshot keyset must use AES-256-GCM-HKDF-SHA256 with 4 KiB segments")
		}
	}
	return nil
}

// MaxPlainBytes reports the configured limit for both seal and restore.
func (c *Codec) MaxPlainBytes() int64 { return c.max }

func (c *Codec) aad(scope Scope) ([]byte, error) {
	if scope.PlainBytes <= 0 || scope.PlainBytes > c.max {
		return nil, errors.New("snapshot size outside configured limits")
	}
	out := []byte(Format + "\x00")
	for _, field := range []string{scope.Workspace, scope.Sender, scope.Receiver, scope.SnapshotID, scope.Dataset, scope.KeyID} {
		if !component.MatchString(field) {
			return nil, errors.New("invalid snapshot scope component")
		}
		out = binary.BigEndian.AppendUint16(out, uint16(len(field)))
		out = append(out, field...)
	}
	return binary.BigEndian.AppendUint64(out, uint64(scope.PlainBytes)), nil
}

type cancelReader struct {
	ctx context.Context
	src io.Reader
}

func (r cancelReader) Read(dst []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(dst)
}

func copyExact(dst io.Writer, src io.Reader, size int64) error {
	n, err := io.Copy(dst, io.LimitReader(src, size))
	if err != nil {
		return fmt.Errorf("copy snapshot bytes: %w", err)
	}
	if n != size {
		return errors.New("snapshot size mismatch")
	}
	// A read after the last plaintext byte forces the decrypter to see the
	// authenticated end-of-stream rather than accepting a partial prefix.
	var trailing [1]byte
	if _, err := io.ReadFull(src, trailing[:]); err != io.EOF {
		if err != nil {
			return fmt.Errorf("verify snapshot end: %w", err)
		}
		return errors.New("snapshot has trailing data")
	}
	return nil
}

// Seal writes a complete Tink ciphertext on success. The destination can hold
// partial ciphertext on any write error; its owner must discard it then.
// Nothing here publishes to a bucket or changes a live database.
func (c *Codec) Seal(ctx context.Context, dst io.Writer, src io.Reader, scope Scope) error {
	aad, err := c.aad(scope)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	writer, err := c.aead.NewEncryptingWriter(dst, aad)
	if err != nil {
		return fmt.Errorf("start snapshot encryptor: %w", err)
	}
	if err := copyExact(writer, cancelReader{ctx, src}, scope.PlainBytes); err != nil {
		// Do not close/finalize a truncated or oversize source stream.
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("finalize snapshot ciphertext: %w", err)
	}
	return nil
}

// DecodeToStaging writes a private newly named staging file. It does not open
// or modify any target DB. On success the caller owns deletion and must verify
// SQLite integrity before isolated restore. On failure no path is returned.
// stagingDir must be a trusted existing service-owned private directory.
func (c *Codec) DecodeToStaging(ctx context.Context, stagingDir string, src io.Reader, scope Scope) (path string, err error) {
	aad, err := c.aad(scope)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := checkStaging(stagingDir); err != nil {
		return "", err
	}
	// Bound bytes read even from duck-typed object storage readers. The 4 KiB
	// Tink template's tag overhead is well below 2% + 1 KiB. Keep the limit
	// above valid overhead while prohibiting unbounded input.
	maxCipher := scope.PlainBytes + scope.PlainBytes/50 + 1024
	source := cancelReader{ctx, src}
	limited := &io.LimitedReader{R: source, N: maxCipher}
	reader, err := c.aead.NewDecryptingReader(limited, aad)
	if err != nil {
		return "", fmt.Errorf("start snapshot decryptor: %w", err)
	}
	file, err := os.CreateTemp(stagingDir, ".wick-snapshot-*.sqlite")
	if err != nil {
		return "", fmt.Errorf("create private snapshot staging: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(file.Name()))
		}
	}()
	err = copyExact(file, reader, scope.PlainBytes)
	if err == nil && limited.N == 0 {
		err = errors.New("snapshot reached ciphertext byte limit")
	}
	if err == nil {
		// Some stream implementations may report plaintext EOF while there
		// is still unread transport data. Reject it rather than publish.
		var trailing [1]byte
		if _, tailErr := io.ReadFull(source, trailing[:]); tailErr != io.EOF {
			err = errors.New("snapshot ciphertext has trailing data or unreadable end")
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return "", fmt.Errorf("stage authenticated snapshot: %w", err)
	}
	return file.Name(), nil
}

func checkStaging(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect snapshot staging: %w", err)
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return errors.New("snapshot staging must be a private non-symlink directory")
	}
	return nil
}
