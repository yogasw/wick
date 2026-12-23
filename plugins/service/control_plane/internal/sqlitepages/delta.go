// Package sqlitepages is a detached, physical SQLite delta candidate. It
// The detached diff/replay logic never opens a live database or sends data.
// An isolated Linux adapter performs guarded page-preserving capture and
// the package contains encrypted delta/journal pilots. Production policy,
// private authority transport and signed receipts still require integration.
package sqlitepages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

var ErrInvalid = errors.New("invalid physical SQLite delta")

type Image struct {
	Size int64
	SHA  [32]byte
}
type Manifest struct {
	Generation   uint64
	Base, Target Image
	PageSize     int
	Changed      uint64
}
type Page struct {
	Number uint64
	Data   []byte
}

func image(ctx context.Context, r io.ReaderAt, size, max int64) (Image, int, error) {
	if r == nil || ctx.Err() != nil || size < 512 || size > max {
		return Image{}, 0, ErrInvalid
	}
	h := make([]byte, 100)
	if _, e := r.ReadAt(h, 0); e != nil || !bytes.Equal(h[:16], []byte("SQLite format 3\x00")) {
		return Image{}, 0, ErrInvalid
	}
	n := int(binary.BigEndian.Uint16(h[16:18]))
	if n == 1 {
		n = 65536
	}
	if n < 512 || n > 65536 || n&(n-1) != 0 || size%int64(n) != 0 {
		return Image{}, 0, ErrInvalid
	}
	sum := sha256.New()
	buf := make([]byte, 1<<20)
	defer clear(buf)
	for off := int64(0); off < size; {
		if e := ctx.Err(); e != nil {
			return Image{}, 0, e
		}
		count := min(int64(len(buf)), size-off)
		if _, e := r.ReadAt(buf[:count], off); e != nil {
			return Image{}, 0, ErrInvalid
		}
		sum.Write(buf[:count])
		off += count
	}
	var hash [32]byte
	copy(hash[:], sum.Sum(nil))
	return Image{size, hash}, n, nil
}

// Plan compares immutable detached images. It emits exact ordered changed
// pages, including every new page. The caller must spool ciphertext in a
// temporary transaction and discard it on error; no publication occurs here.
// A page-size change requires a separately authorized baseline.
func Plan(ctx context.Context, base, target io.ReaderAt, bs, ts, max int64, g uint64, emit func(Page) error) (Manifest, error) {
	if g < 2 || g > (1<<53)-1 || emit == nil {
		return Manifest{}, ErrInvalid
	}
	b, p, e := image(ctx, base, bs, max)
	if e != nil {
		return Manifest{}, e
	}
	t, q, e := image(ctx, target, ts, max)
	if e != nil || p != q {
		return Manifest{}, ErrInvalid
	}
	m := Manifest{Generation: g, Base: b, Target: t, PageSize: p}
	a, z := make([]byte, p), make([]byte, p)
	defer clear(a)
	defer clear(z)
	for off := int64(0); off < ts; off += int64(p) {
		if e := ctx.Err(); e != nil {
			return Manifest{}, e
		}
		if _, e = target.ReadAt(z, off); e != nil {
			return Manifest{}, e
		}
		changed := off >= bs
		if !changed {
			if _, e = base.ReadAt(a, off); e != nil {
				return Manifest{}, e
			}
			changed = !bytes.Equal(a, z)
		}
		if changed {
			data := bytes.Clone(z)
			e = emit(Page{uint64(off/int64(p)) + 1, data})
			clear(data)
			if e != nil {
				return Manifest{}, e
			}
			m.Changed++
		}
	}
	return m, nil
}

// Replay writes to a NEW, empty, owner-private detached file only. It never
// opens or overwrites a live DB. Authentication and signed receipt checks
// must precede replay. The caller must delete any failed output and verify
// SQLite integrity/FK/schema plus fsync/atomic installation after success.
func Replay(ctx context.Context, base io.ReaderAt, out *os.File, m Manifest, last uint64, max int64, next func() (Page, error)) error {
	if out == nil || next == nil || last == 0 || last >= (1<<53)-1 || m.Generation != last+1 {
		return ErrInvalid
	}
	st, e := out.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() != 0 {
		return ErrInvalid
	}
	if src, ok := base.(*os.File); ok {
		st2, e := src.Stat()
		if e != nil || os.SameFile(st, st2) {
			return ErrInvalid
		}
	}
	b, p, e := image(ctx, base, m.Base.Size, max)
	if e != nil || b != m.Base || p != m.PageSize || m.Target.Size < int64(p) || m.Target.Size > max || m.Target.Size%int64(p) != 0 || m.Changed > uint64(m.Target.Size/int64(p)) {
		return ErrInvalid
	}
	if e = out.Truncate(m.Target.Size); e != nil {
		return e
	}
	buf := make([]byte, p)
	defer clear(buf)
	size := min(m.Base.Size, m.Target.Size)
	for off := int64(0); off < size; off += int64(p) {
		if e = ctx.Err(); e != nil {
			return e
		}
		if _, e = base.ReadAt(buf, off); e != nil {
			return e
		}
		if n, e := out.WriteAt(buf, off); e != nil || n != p {
			return ErrInvalid
		}
	}
	var prev uint64
	startGrow := uint64(m.Base.Size/int64(p)) + 1
	nextGrow := startGrow
	targetPages := uint64(m.Target.Size / int64(p))
	for i := uint64(0); i < m.Changed; i++ {
		if e = ctx.Err(); e != nil {
			return e
		}
		v, e := next()
		if e != nil || v.Number <= prev || v.Number > targetPages || len(v.Data) != p {
			return ErrInvalid
		}
		if v.Number >= startGrow {
			if v.Number != nextGrow {
				return ErrInvalid
			}
			nextGrow++
		}
		off := int64(v.Number-1) * int64(p)
		if off < m.Base.Size {
			if _, e = base.ReadAt(buf, off); e != nil || bytes.Equal(buf, v.Data) {
				return ErrInvalid
			}
		}
		if n, e := out.WriteAt(v.Data, off); e != nil || n != p {
			return ErrInvalid
		}
		prev = v.Number
	}
	if m.Target.Size > m.Base.Size && nextGrow <= targetPages {
		return ErrInvalid
	}
	if _, e := next(); e != io.EOF {
		return ErrInvalid
	}
	t, q, e := image(ctx, out, m.Target.Size, max)
	if e != nil || q != p || t != m.Target {
		return ErrInvalid
	}
	return nil
}
