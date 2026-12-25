package snapshotstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ImmutableChunkRequest is derived locally from an exact signed chunk
// manifest. It names only one immutable ciphertext object, never stage
// storage, a caller-selected bucket, or an arbitrary path.
type ImmutableChunkRequest struct {
	Reference      string
	Index          int
	Bytes          int64
	SHA256         string
	ManifestSHA256 string
}

// OpenImmutableChunk is a trusted private transport. It must reauthorize
// the recipient, resolve only the supplied immutable identity, enforce time
// and size bounds, and honor context cancellation. No public storage access
// is supplied by this package.
type OpenImmutableChunk func(context.Context, ImmutableChunkRequest) (io.ReadCloser, error)

// ChunkRestoreRequest contains independently authorized local destination
// context, not a policy derived from the remote manifest or receipt.
type ChunkRestoreRequest struct {
	Intent       BaselineIntent
	CipherDir    string // private, trusted disk or tmpfs; holds ciphertext only
	PlainScratch string // private, trusted tmpfs; swap must be protected
}

// ChunkRestoreAuthority must check current receiver authorization, exact
// manifest digest, generation/epoch and intended isolated restore.
// Calls do not confer distributed atomic authorization.
type ChunkRestoreAuthority func(context.Context, ChunkRestoreRequest, string) error

func validChunkDigest(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	raw, err := hex.DecodeString(s)
	return err == nil && hex.EncodeToString(raw) == s
}

func restoreManifestMatches(m ChunkManifest, i BaselineIntent) bool {
	scope := Scope{
		Workspace: m.Workspace, Sender: m.Sender, Receiver: m.Receiver,
		SnapshotID: m.SnapshotID, Dataset: m.Dataset, KeyID: m.KeyID, PlainBytes: m.PlainBytes,
	}
	if !validBaseline(i) || m.Format != Format || scope != i.Scope ||
		m.Generation != i.Generation || m.KeyEpoch != i.KeyEpoch || m.GraphID != i.GraphID || m.PolicyEpoch != i.PolicyEpoch ||
		m.CipherBytes <= m.PlainBytes || m.CipherBytes > ciphertextBudget(m.PlainBytes) ||
		m.CipherBytes > chunkProviderHardLimit || !validChunkDigest(m.CipherSHA256) ||
		int64(len(m.ChunkSHA256s)) != (m.CipherBytes+ChunkBytes-1)/ChunkBytes {
		return false
	}
	for _, v := range []string{scope.Workspace, scope.Sender, scope.Receiver, scope.Dataset, scope.SnapshotID, scope.KeyID} {
		if !component.MatchString(v) {
			return false
		}
	}
	for _, digest := range m.ChunkSHA256s {
		if !validChunkDigest(digest) {
			return false
		}
	}
	return true
}

func immutableChunkRequest(m ChunkManifest, digest string, i int) (ImmutableChunkRequest, error) {
	ref := strings.Join([]string{"wick-chunk-immutable", "v1", m.Workspace, m.Dataset,
		m.Sender, m.Receiver, m.SnapshotID, m.KeyID, strconv.FormatUint(m.Generation, 10),
		strconv.FormatUint(uint64(m.KeyEpoch), 10), m.CipherSHA256, digest, strconv.Itoa(i),
		m.ChunkSHA256s[i]}, "/")
	if len(ref) > 1024 {
		return ImmutableChunkRequest{}, errors.New("invalid immutable chunk reference")
	}
	return ImmutableChunkRequest{Reference: ref, Index: i, Bytes: min(int64(ChunkBytes), m.CipherBytes-int64(i)*ChunkBytes),
		SHA256: m.ChunkSHA256s[i], ManifestSHA256: digest}, nil
}

// CheckChunkedRestore reconstructs the exact authenticated ciphertext in a
// private temporary file, checks every indexed digest and the full digest,
// decrypts with the native codec into separate trusted tmpfs, and calls the
// receiver's trusted schema/integrity validator. The validator must open the
// staging path read-only, and must not retain or install it.
//
// This method is validation only: neither path is returned; both artifacts
// are removed on all outcomes. It does not advance a checkpoint, publish a
// database, invoke migrations, start a service, or make a grant an arbitrary
// bucket capability. Actual activation must independently recheck policy and
// perform the atomic receiver checkpoint/installation.
func (c *Codec) CheckChunkedRestore(ctx context.Context, req ChunkRestoreRequest, m ChunkManifest, receipt *ChunkReceipt,
	key *ecdsa.PublicKey, now func() time.Time, authorize ChunkRestoreAuthority, open OpenImmutableChunk,
	validate func(context.Context, string) error) error {
	return c.WithVerifiedChunkedRestore(ctx, req, m, receipt, key, now, authorize, open, validate, nil)
}

// WithVerifiedChunkedRestore exposes the authenticated and verified staging
// file only inside a trusted detached consumer callback. The callback may
// copy to an independently approved new recovery destination, never replace
// the live database. It must invoke reauthorize immediately before any
// publication, undo its own partial publication on error, and not retain
// the tmpfs staging path. reauthorize is scoped to this exact manifest and
// receipt and is valid only during the synchronous callback.
// The plain and cipher staging artifacts are still always removed.
func (c *Codec) WithVerifiedChunkedRestore(ctx context.Context, req ChunkRestoreRequest, m ChunkManifest, receipt *ChunkReceipt,
	key *ecdsa.PublicKey, now func() time.Time, authorize ChunkRestoreAuthority, open OpenImmutableChunk,
	validate func(context.Context, string) error,
	use func(context.Context, string, string, func() error) error) error {
	return c.withVerifiedChunkedRestore(ctx, req, m, receipt, key, now, authorize, open, validate, use, "")
}

// WithVerifiedJoinChunkedRestore retains the original historical receipt and
// original AEAD manifest scope. The exact historical receipt digest must come
// from a separate, currently authorized recipient-specific Join permit.
// This never converts a historical receipt alone into a live storage grant:
// authorize must recheck the exact signed Join permit before every phase.
func (c *Codec) WithVerifiedJoinChunkedRestore(ctx context.Context, req ChunkRestoreRequest, m ChunkManifest, receipt *ChunkReceipt,
	key *ecdsa.PublicKey, now func() time.Time, approvedReceiptDigest string, authorize ChunkRestoreAuthority, open OpenImmutableChunk,
	validate func(context.Context, string) error,
	use func(context.Context, string, string, func() error) error) error {
	if !validChunkDigest(approvedReceiptDigest) || use == nil {
		return errors.New("exact Join restore authorization required")
	}
	return c.withVerifiedChunkedRestore(ctx, req, m, receipt, key, now, authorize, open, validate, use, approvedReceiptDigest)
}

func (c *Codec) withVerifiedChunkedRestore(ctx context.Context, req ChunkRestoreRequest, m ChunkManifest, receipt *ChunkReceipt,
	key *ecdsa.PublicKey, now func() time.Time, authorize ChunkRestoreAuthority, open OpenImmutableChunk,
	validate func(context.Context, string) error,
	use func(context.Context, string, string, func() error) error, approvedReceiptDigest string) (retErr error) {
	if c == nil || now == nil || authorize == nil || open == nil || validate == nil ||
		!restoreManifestMatches(m, req.Intent) || receipt == nil || len(receipt.Claims) != 16 ||
		len(receipt.Signature) == 0 || len(receipt.Signature) > 80 {
		return errors.New("invalid chunk restore dependencies or manifest")
	}
	// Freeze the remote metadata before callbacks; the caller must not
	// concurrently mutate arguments while entering this function.
	m.ChunkSHA256s = append([]string(nil), m.ChunkSHA256s...)
	stable := &ChunkReceipt{Claims: make([]json.RawMessage, 16), Signature: append([]byte(nil), receipt.Signature...)}
	for i, claim := range receipt.Claims {
		if len(claim) == 0 || len(claim) > 1024 {
			return errors.New("invalid chunk receipt claim size")
		}
		stable.Claims[i] = append([]byte(nil), claim...)
	}
	if _, err := c.aad(req.Intent.Scope); err != nil {
		return err
	}
	digest, err := chunkManifestDigest(m)
	if err != nil {
		return err
	}
	// Every digest is a fixed-length lowercase hex string. The last
	// index has the longest decimal representation, so check its key
	// length before any remote call.
	if _, err := immutableChunkRequest(m, digest, len(m.ChunkSHA256s)-1); err != nil {
		return err
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if approvedReceiptDigest == "" {
			if err := verifyChunkReceipt(now(), key, m, digest, stable); err != nil {
				return err
			}
		} else {
			// Verify exact retained signed receipt including its original DER
			// signature encoded with standard padded base64, not a renewed
			// or rewritten receipt.
			raw, err := json.Marshal(stable)
			if err != nil {
				return err
			}
			d := sha256.Sum256(raw)
			if hex.EncodeToString(d[:]) != approvedReceiptDigest {
				return errors.New("Join receipt differs from exact authorized receipt")
			}
			if err := VerifyHistoricalChunkReceipt(key, req.Intent, m, digest, stable); err != nil {
				return err
			}
		}
		return authorize(ctx, req, digest)
	}
	if err := check(); err != nil {
		return err
	}
	for _, dir := range []string{req.CipherDir, req.PlainScratch} {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return errors.New("chunk restore requires trusted absolute clean directories")
		}
		if _, err := baselineDir(filepath.Join(dir, ".check")); err != nil {
			return err
		}
	}
	if err := checkTransferScratch(req.PlainScratch); err != nil {
		return err
	}
	cipher, err := os.CreateTemp(req.CipherDir, ".wick-chunk-cipher-*")
	if err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, cipher.Close(), os.Remove(cipher.Name()))
	}()
	buf := make([]byte, ChunkBytes)
	defer clear(buf)
	hash := sha256.New()
	var total int64
	for i := range m.ChunkSHA256s {
		if err := check(); err != nil {
			return err
		}
		entry, err := immutableChunkRequest(m, digest, i)
		if err != nil {
			return err
		}
		reader, err := open(ctx, entry)
		if err != nil {
			if reader != nil {
				err = errors.Join(err, reader.Close())
			}
			return err
		}
		if reader == nil {
			return errors.New("immutable chunk unavailable")
		}
		data := buf[:entry.Bytes]
		_, readErr := io.ReadFull(cancelReader{ctx, reader}, data)
		if readErr == nil {
			var extra [1]byte
			if _, err := io.ReadFull(cancelReader{ctx, reader}, extra[:]); err != io.EOF {
				readErr = errors.New("immutable chunk has trailing or unreadable data")
			}
		}
		closeErr := reader.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != entry.SHA256 {
			return errors.New("immutable chunk differs from signed manifest")
		}
		if err := check(); err != nil {
			return err
		}
		if _, err := cipher.Write(data); err != nil {
			return err
		}
		_, _ = hash.Write(data)
		total += int64(len(data))
	}
	if total != m.CipherBytes || hex.EncodeToString(hash.Sum(nil)) != m.CipherSHA256 {
		return errors.New("reconstructed ciphertext differs from signed complete digest")
	}
	if _, err := cipher.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	// A separately named directory lets cleanup also remove any staging
	// artifacts, even when the verifier fails. Only tmpfs may hold plaintext.
	plain, err := os.MkdirTemp(req.PlainScratch, ".wick-chunk-plain-*")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(plain)) }()
	path, err := c.RetrieveObject(ctx, plain, cipher, req.Intent.Scope, ObjectManifest{
		Format: Format, Scope: req.Intent.Scope, CipherBytes: m.CipherBytes, Digest: m.CipherSHA256,
	})
	if err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if err := validate(ctx, path); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if use == nil {
		return nil
	}
	return use(ctx, path, digest, check)
}
