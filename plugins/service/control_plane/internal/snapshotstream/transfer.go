package snapshotstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
)

// ObjectManifest is immutable storage metadata, not a grant. A trusted layer
// must sign it together with workspace policy and issuer/replay generation.
type ObjectManifest struct {
	// StorageRef is populated only by the publication grant, not staging.
	StorageRef  string
	Format      string
	Scope       Scope
	CipherBytes int64
	Digest      string
}

// StagedObject is an unpublished ciphertext stream. Commit records immutable
// bytes but must not advance a discoverable snapshot head. Abort must clean
// partial state even when ctx was canceled; real stores need timeout and
// orphan cleanup for ambiguous commits and crashes.
type StagedObject interface {
	io.Writer
	Commit(context.Context, ObjectManifest) error
	Abort() error
}

// StageFactory provisions an authorized destination with a hard byte budget.
type StageFactory func(context.Context, Scope, int64) (StagedObject, error)

func ciphertextBudget(plain int64) int64 { return plain + plain/50 + 1024 }

type byteMeter struct {
	remain int64
	count  int64
	digest hash.Hash
	dst    io.Writer
}

func (m *byteMeter) Write(p []byte) (int, error) {
	if int64(len(p)) > m.remain {
		return 0, errors.New("snapshot ciphertext exceeds transfer budget")
	}
	n, err := m.dst.Write(p)
	if n >= 0 && n <= len(p) {
		m.remain -= int64(n)
		m.count += int64(n)
		_, _ = m.digest.Write(p[:n])
		if n != len(p) && err == nil {
			err = io.ErrShortWrite
		}
		return n, err
	}
	return 0, errors.New("invalid snapshot staging writer")
}

// StageObject seals to a bounded staging sink without a full ciphertext
// buffer. The caller retains responsibility for live authorization and CAS.
func (c *Codec) StageObject(ctx context.Context, begin StageFactory, plaintext io.Reader, scope Scope) (_ ObjectManifest, err error) {
	if begin == nil || plaintext == nil {
		return ObjectManifest{}, errors.New("snapshot transfer requires a source and sink")
	}
	if _, err := c.aad(scope); err != nil {
		return ObjectManifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObjectManifest{}, err
	}
	budget := ciphertextBudget(scope.PlainBytes)
	staged, err := begin(ctx, scope, budget)
	if err != nil {
		return ObjectManifest{}, err
	}
	if staged == nil {
		return ObjectManifest{}, errors.New("snapshot staging unavailable")
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, staged.Abort())
		}
	}()
	meter := &byteMeter{remain: budget, digest: sha256.New(), dst: staged}
	if err := c.Seal(ctx, meter, plaintext, scope); err != nil {
		return ObjectManifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObjectManifest{}, err
	}
	m := ObjectManifest{Format: Format, Scope: scope, CipherBytes: meter.count, Digest: hex.EncodeToString(meter.digest.Sum(nil))}
	if err := staged.Commit(ctx, m); err != nil {
		return ObjectManifest{}, err
	}
	return m, nil
}

// RetrieveObject verifies bytes and the externally authenticated manifest,
// then returns only a private staging file. It never publishes a live DB.
func (c *Codec) RetrieveObject(ctx context.Context, stagingDir string, ciphertext io.Reader, expected Scope, trusted ObjectManifest) (string, error) {
	if ciphertext == nil || trusted.Format != Format || trusted.Scope != expected ||
		trusted.CipherBytes <= expected.PlainBytes || trusted.CipherBytes > ciphertextBudget(expected.PlainBytes) {
		return "", errors.New("snapshot object manifest does not match approved scope")
	}
	if _, err := c.aad(expected); err != nil {
		return "", err
	}
	want, err := hex.DecodeString(trusted.Digest)
	if err != nil || len(want) != sha256.Size || hex.EncodeToString(want) != trusted.Digest {
		return "", errors.New("invalid snapshot object digest")
	}
	// Only the caller-provisioned, trusted memory-backed directory may hold
	// plaintext. Host policy must additionally protect swap and cleanup.
	if err := checkTransferScratch(stagingDir); err != nil {
		return "", err
	}
	// One extra byte is allowed only to detect trailing input. Decryption still
	// bounds and authenticates its stream; on any mismatch discard staging.
	limited := &io.LimitedReader{R: ciphertext, N: trusted.CipherBytes + 1}
	h := sha256.New()
	path, err := c.DecodeToStaging(ctx, stagingDir, io.TeeReader(limited, h), expected)
	if err != nil {
		return "", err
	}
	if limited.N != 1 || hex.EncodeToString(h.Sum(nil)) != trusted.Digest {
		return "", errors.Join(errors.New("snapshot object differs from the approved manifest"), os.Remove(path))
	}
	return path, nil
}
