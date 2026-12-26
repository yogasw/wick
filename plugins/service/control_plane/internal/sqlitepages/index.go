package sqlitepages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
)

var ErrDeltaBudget = errors.New("physical delta exceeds approved changed-byte budget; explicit baseline review required")
var ErrNoChanges = errors.New("detached SQLite image has no changes")

// PageIndex is an in-memory checkpoint candidate, not authorization. A
// production caller must encrypt/authenticate it and bind its exact image
// and generation to the verified receipt before making it durable. It
// contains hashes, never plaintext page contents.
type PageIndex struct {
	Generation uint64
	Image      Image
	PageSize   int
	Hashes     [][32]byte
}

// Index builds a bounded page-hash index for an immutable detached image.
// The full digest is calculated in the same scan as the individual hashes.
func Index(ctx context.Context, r io.ReaderAt, size, max int64, g uint64) (PageIndex, error) {
	if g < 1 || g > (1<<53)-1 || r == nil || size < 512 || size > max || max > 512<<20 {
		return PageIndex{}, ErrInvalid
	}
	header := make([]byte, 100)
	if _, err := r.ReadAt(header, 0); err != nil || !bytes.Equal(header[:16], []byte("SQLite format 3\x00")) {
		return PageIndex{}, ErrInvalid
	}
	p := int(header[16])<<8 | int(header[17])
	if p == 1 {
		p = 65536
	}
	if p < 512 || p > 65536 || p&(p-1) != 0 || size%int64(p) != 0 {
		return PageIndex{}, ErrInvalid
	}
	i := PageIndex{Generation: g, Image: Image{Size: size}, PageSize: p, Hashes: make([][32]byte, 0, size/int64(p))}
	b := make([]byte, p)
	defer clear(b)
	h := sha256.New()
	for off := int64(0); off < size; off += int64(p) {
		if err := ctx.Err(); err != nil {
			return PageIndex{}, err
		}
		if _, err := r.ReadAt(b, off); err != nil {
			return PageIndex{}, ErrInvalid
		}
		h.Write(b)
		i.Hashes = append(i.Hashes, sha256.Sum256(b))
	}
	copy(i.Image.SHA[:], h.Sum(nil))
	return i, nil
}
func validIndex(i PageIndex, expected Image, g uint64, max int64) bool {
	p := i.PageSize
	return i.Generation == g && g >= 1 && g < (1<<53)-1 && i.Image == expected && i.Image.Size >= int64(p) && i.Image.Size <= max && p >= 512 && p <= 65536 && p&(p-1) == 0 && i.Image.Size%int64(p) == 0 && int64(len(i.Hashes)) == i.Image.Size/int64(p)
}

// PlanIndexed diffs an immutable target against a receipt-bound prior index.
// The caller supplies the expected verified base image/generation, distinct
// from the index itself. An index with wrong scope/digest must never be used.
// Check the complete changed-byte budget before emitting a single page.
// The returned next index is provisional until a verified receipt arrives.
// An over-budget/missing index pauses sync; never send a full image silently.
func PlanIndexed(ctx context.Context, base PageIndex, expected Image, last uint64, target io.ReaderAt, size, max, changedBudget int64, emit func(Page) error) (Manifest, PageIndex, error) {
	if emit == nil {
		return Manifest{}, PageIndex{}, ErrInvalid
	}
	m, next, err := planIndexedMetadata(ctx, base, expected, last, target, size, max, changedBudget)
	if err != nil {
		return Manifest{}, PageIndex{}, err
	}
	if err = emitIndexedPages(ctx, base, next, target, emit); err != nil {
		return Manifest{}, PageIndex{}, err
	}
	return m, next, nil
}

func planIndexedMetadata(ctx context.Context, base PageIndex, expected Image, last uint64, target io.ReaderAt, size, max, changedBudget int64) (Manifest, PageIndex, error) {
	if !validIndex(base, expected, last, max) || changedBudget <= 0 || changedBudget > max {
		return Manifest{}, PageIndex{}, ErrInvalid
	}
	next, err := Index(ctx, target, size, max, last+1)
	if err != nil || next.PageSize != base.PageSize {
		return Manifest{}, PageIndex{}, ErrInvalid
	}
	if next.Image == base.Image {
		return Manifest{}, PageIndex{}, ErrNoChanges
	}
	m := Manifest{Generation: last + 1, Base: base.Image, Target: next.Image, PageSize: next.PageSize}
	for n := range next.Hashes {
		if changedPage(base, next, n) {
			m.Changed++
		}
		if m.Changed > uint64(changedBudget/int64(m.PageSize)) {
			return Manifest{}, PageIndex{}, ErrDeltaBudget
		}
	}
	return m, next, nil
}
func changedPage(base, next PageIndex, n int) bool {
	return n >= len(base.Hashes) || base.Hashes[n] != next.Hashes[n]
}
func emitIndexedPages(ctx context.Context, base, next PageIndex, target io.ReaderAt, emit func(Page) error) error {
	buf := make([]byte, next.PageSize)
	defer clear(buf)
	for n := range next.Hashes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !changedPage(base, next, n) {
			continue
		}
		if _, err := target.ReadAt(buf, int64(n)*int64(next.PageSize)); err != nil || sha256.Sum256(buf) != next.Hashes[n] {
			return ErrInvalid
		}
		data := bytes.Clone(buf)
		err := emit(Page{Number: uint64(n) + 1, Data: data})
		clear(data)
		if err != nil {
			return err
		}
	}
	return nil
}
