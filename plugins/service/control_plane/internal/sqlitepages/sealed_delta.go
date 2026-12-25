package sqlitepages

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
)

var ErrSealedDelta = errors.New("invalid encrypted physical delta")
var component = regexp.MustCompile("^[A-Za-z0-9._-]{1,128}$")
var digestHex = regexp.MustCompile("^[a-f0-9]{64}$")

const deltaMagic = "WICKPDEL1"
const maxHeader = 4096

// DeltaScope binds the existing verified baseline receipt and the immediately
// preceding receipt to a single enrolled sender and recipient. A production
// authority must independently verify these claims before allowing delivery.
type DeltaScope struct {
	Workspace, Sender, Receiver, Dataset, KeyID string
	KeyEpoch                                    uint32
	RootReceiptSHA256, PreviousReceiptSHA256    string
	Generation                                  uint64
}
type CipherIdentity struct {
	Bytes int64
	SHA   [32]byte
}

func scopeBytes(s DeltaScope) ([]byte, error) {
	for _, v := range []string{s.Workspace, s.Sender, s.Receiver, s.Dataset, s.KeyID} {
		if !component.MatchString(v) {
			return nil, ErrSealedDelta
		}
	}
	if s.KeyEpoch == 0 || s.Generation < 1 || s.Generation > (1<<53)-1 || !digestHex.MatchString(s.RootReceiptSHA256) || !digestHex.MatchString(s.PreviousReceiptSHA256) {
		return nil, ErrSealedDelta
	}
	return json.Marshal(s)
}

// A dedicated wrapped delta key is required. Separate derived subkeys for
// page records and local indexes prevent cross-purpose ciphertext reuse.
func scopedAEAD(key []byte, s DeltaScope, purpose string) (cipher.AEAD, []byte, error) {
	if len(key) != 32 {
		return nil, nil, ErrSealedDelta
	}
	raw, err := scopeBytes(s)
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(raw)
	derived, err := hkdf.Key(sha256.New, key, sum[:], "wick/sqlite-pages/"+purpose+"/v1", 32)
	if err != nil {
		return nil, nil, err
	}
	defer clear(derived)
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, nil, err
	}
	a, err := cipher.NewGCMWithRandomNonce(block)
	return a, append([]byte("wick/sqlite-pages/"+purpose+"/v1\x00"), raw...), err
}
func pageAAD(aad []byte, headerHash [32]byte, ordinal uint64) []byte {
	b := make([]byte, len(aad)+32+8)
	copy(b, aad)
	copy(b[len(aad):], headerHash[:])
	binary.BigEndian.PutUint64(b[len(aad)+32:], ordinal)
	return b
}

type counterWriter struct {
	w io.Writer
	n int64
}

func (w *counterWriter) Write(b []byte) (int, error) {
	n, e := w.w.Write(b)
	w.n += int64(n)
	if e == nil && n != len(b) {
		e = io.ErrShortWrite
	}
	return n, e
}

// SealIndexedDelta writes only authenticated ciphertext records, never a
// plaintext delta spool. The caller must supply a new private temporary
// ciphertext file and persist the exact bytes until a verified receipt.
// The provisional next index must not advance the sender checkpoint yet.
func SealIndexedDelta(ctx context.Context, dst io.Writer, key []byte, scope DeltaScope, base PageIndex, expected Image, target io.ReaderAt, size, max, budget int64) (CipherIdentity, Manifest, PageIndex, error) {
	if dst == nil || scope.Generation != base.Generation+1 {
		return CipherIdentity{}, Manifest{}, PageIndex{}, ErrSealedDelta
	}
	m, next, err := planIndexedMetadata(ctx, base, expected, base.Generation, target, size, max, budget)
	if err != nil {
		return CipherIdentity{}, Manifest{}, PageIndex{}, err
	}
	a, aad, err := scopedAEAD(key, scope, "delta")
	if err != nil {
		return CipherIdentity{}, Manifest{}, PageIndex{}, err
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return CipherIdentity{}, Manifest{}, PageIndex{}, err
	}
	header := a.Seal(nil, nil, plain, append(bytes.Clone(aad), []byte("\x00header")...))
	clear(plain)
	if len(header) > maxHeader {
		return CipherIdentity{}, Manifest{}, PageIndex{}, ErrSealedDelta
	}
	h := sha256.New()
	out := &counterWriter{w: io.MultiWriter(dst, h)}
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(header)))
	if _, err = out.Write([]byte(deltaMagic)); err != nil {
		return CipherIdentity{}, Manifest{}, PageIndex{}, err
	}
	if _, err = out.Write(n[:]); err != nil {
		return CipherIdentity{}, Manifest{}, PageIndex{}, err
	}
	if _, err = out.Write(header); err != nil {
		return CipherIdentity{}, Manifest{}, PageIndex{}, err
	}
	headerHash := sha256.Sum256(header)
	var ordinal uint64
	err = emitIndexedPages(ctx, base, next, target, func(p Page) error {
		ordinal++
		plain := make([]byte, 8+len(p.Data))
		defer clear(plain)
		binary.BigEndian.PutUint64(plain, p.Number)
		copy(plain[8:], p.Data)
		sealed := a.Seal(nil, nil, plain, pageAAD(aad, headerHash, ordinal))
		_, err := out.Write(sealed)
		return err
	})
	if err != nil || ordinal != m.Changed {
		return CipherIdentity{}, Manifest{}, PageIndex{}, ErrSealedDelta
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return CipherIdentity{out.n, digest}, m, next, nil
}

// ReplaySealedDelta accepts only a receipt-authorized immutable ciphertext
// spool, verifies its complete identity before decrypting, and writes a new
// private detached image. The authorization callback is mandatory and
// must verify the real receipt/lease; the test stub is not production.
func ReplaySealedDelta(ctx context.Context, sealed *os.File, identity CipherIdentity, authorize func(context.Context, DeltaScope, CipherIdentity) error, key []byte, scope DeltaScope, base io.ReaderAt, expected Image, out *os.File, max, budget int64) error {
	return replaySealedDelta(ctx, sealed, identity, authorize, key, scope, base, expected, out, max, budget, nil)
}

// ReplaySealedDeltaWithTargetBudget checks protected output capacity against
// the authenticated target size before truncation or any plaintext writes.
func ReplaySealedDeltaWithTargetBudget(ctx context.Context, sealed *os.File, identity CipherIdentity, authorize func(context.Context, DeltaScope, CipherIdentity) error, key []byte, scope DeltaScope, base io.ReaderAt, expected Image, out *os.File, max, budget int64, checkTarget func(int64) error) error {
	if checkTarget == nil {
		return ErrSealedDelta
	}
	return replaySealedDelta(ctx, sealed, identity, authorize, key, scope, base, expected, out, max, budget, checkTarget)
}

func replaySealedDelta(ctx context.Context, sealed *os.File, identity CipherIdentity, authorize func(context.Context, DeltaScope, CipherIdentity) error, key []byte, scope DeltaScope, base io.ReaderAt, expected Image, out *os.File, max, budget int64, checkTarget func(int64) error) error {
	if sealed == nil || authorize == nil || scope.Generation < 2 || budget <= 0 || budget > max || max > 512<<20 ||
		identity.Bytes < int64(len(deltaMagic)+4+28) || identity.Bytes > budget+(budget/512)*36+maxHeader+20 {
		return ErrSealedDelta
	}
	if err := authorize(ctx, scope, identity); err != nil {
		return ErrSealedDelta
	}
	info, err := sealed.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != identity.Bytes {
		return ErrSealedDelta
	}
	h := sha256.New()
	r := io.NewSectionReader(sealed, 0, identity.Bytes)
	buffer := make([]byte, 64<<10)
	defer clear(buffer)
	for remaining := identity.Bytes; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(int64(len(buffer)), remaining)
		if _, err := io.ReadFull(r, buffer[:n]); err != nil {
			return ErrSealedDelta
		}
		h.Write(buffer[:n])
		remaining -= n
	}
	if !bytes.Equal(h.Sum(nil), identity.SHA[:]) {
		return ErrSealedDelta
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return err
	}
	magic := make([]byte, len(deltaMagic))
	if _, err = io.ReadFull(r, magic); err != nil || string(magic) != deltaMagic {
		return ErrSealedDelta
	}
	var size [4]byte
	if _, err = io.ReadFull(r, size[:]); err != nil {
		return ErrSealedDelta
	}
	headerSize := binary.BigEndian.Uint32(size[:])
	if headerSize < 28 || headerSize > maxHeader {
		return ErrSealedDelta
	}
	header := make([]byte, headerSize)
	if _, err = io.ReadFull(r, header); err != nil {
		return ErrSealedDelta
	}
	a, aad, err := scopedAEAD(key, scope, "delta")
	if err != nil {
		return err
	}
	plain, err := a.Open(nil, nil, header, append(bytes.Clone(aad), []byte("\x00header")...))
	if err != nil {
		return ErrSealedDelta
	}
	defer clear(plain)
	var m Manifest
	if json.Unmarshal(plain, &m) != nil {
		return ErrSealedDelta
	}
	canonical, err := json.Marshal(m)
	if err != nil || !bytes.Equal(canonical, plain) || m.Generation != scope.Generation || m.Base != expected || m.PageSize < 512 || m.PageSize > 65536 ||
		m.PageSize&(m.PageSize-1) != 0 || m.Changed > uint64(budget/int64(m.PageSize)) ||
		m.Target.Size < int64(m.PageSize) || m.Target.Size > max || m.Target.Size%int64(m.PageSize) != 0 ||
		m.Changed > uint64(m.Target.Size/int64(m.PageSize)) {
		return ErrSealedDelta
	}
	if identity.Bytes != int64(len(deltaMagic)+4)+int64(headerSize)+int64(m.Changed)*int64(8+m.PageSize+a.Overhead()) {
		return ErrSealedDelta
	}
	if checkTarget != nil {
		if err := checkTarget(m.Target.Size); err != nil {
			return err
		}
	}
	headerHash := sha256.Sum256(header)
	var ordinal uint64
	var last []byte
	defer func() { clear(last) }()
	err = Replay(ctx, base, out, m, scope.Generation-1, max, func() (Page, error) {
		clear(last)
		if ordinal == m.Changed {
			if err := authorize(ctx, scope, identity); err != nil {
				return Page{}, ErrSealedDelta
			}
			return Page{}, io.EOF
		}
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		ordinal++
		record := make([]byte, 8+m.PageSize+a.Overhead())
		if _, err := io.ReadFull(r, record); err != nil {
			return Page{}, ErrSealedDelta
		}
		last, err = a.Open(nil, nil, record, pageAAD(aad, headerHash, ordinal))
		if err != nil || len(last) != 8+m.PageSize {
			return Page{}, ErrSealedDelta
		}
		return Page{Number: binary.BigEndian.Uint64(last[:8]), Data: last[8:]}, nil
	})
	if err != nil {
		return err
	}
	if err = authorize(ctx, scope, identity); err != nil {
		return ErrSealedDelta
	}
	return nil
}
