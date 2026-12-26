//go:build linux && !android

package sqlitepages

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

var ErrCapture = errors.New("page-preserving SQLite capture unavailable")

// ErrVerifiedSchemaDrift indicates a detached image passed exact pre-pinned
// new-schema integrity and FK checks but cannot be diffed against the old root.
// It is a candidate trigger only, never upload authority.
var ErrVerifiedSchemaDrift = errors.New("verified schema transition requires explicit owner baseline approval")

// VerifiedSchemaDriftError carries only the exact independently configured
// target digest checked on the detached image. Error deliberately omits it.
type VerifiedSchemaDriftError struct{ TargetSHA256 string }

func (e *VerifiedSchemaDriftError) Error() string { return ErrVerifiedSchemaDrift.Error() }
func (e *VerifiedSchemaDriftError) Unwrap() error { return ErrVerifiedSchemaDrift }

// CaptureOnline uses the pinned SQLite library's online backup API, not a raw
// copy of the live DB/WAL and not VACUUM INTO. It operates only inside the
// caller's independently approved lifecycle and bounded private scratch lease.
// The guard must revalidate that lease; this helper does not grant authority.
// Only a fully finished, bounded detached image may be used for a page diff.
// There is no network access or automatic fallback to another capture mode.
func CaptureOnline(ctx context.Context, source, dest string, maxBytes int64, guard func(context.Context) error) (Image, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	bad := func(stage string) (Image, error) { return Image{}, fmt.Errorf("%w: %s", ErrCapture, stage) }
	if guard == nil || maxBytes < 512 || ctx.Err() != nil ||
		!filepath.IsAbs(source) || filepath.Clean(source) != source || !filepath.IsAbs(dest) || filepath.Clean(dest) != dest || source == dest {
		return bad("invalid bounds or paths")
	}
	parent := filepath.Dir(dest)
	if path, err := filepath.EvalSymlinks(source); err != nil || path != source {
		return bad("source path")
	}
	if path, err := filepath.EvalSymlinks(parent); err != nil || path != parent {
		return bad("scratch path")
	}
	src, err := os.Lstat(source)
	if err != nil || !src.Mode().IsRegular() || src.Mode().Perm() != 0600 || src.Size() < 512 || src.Size() > maxBytes || !ownedByCaller(src) {
		return bad("source identity or size")
	}
	dir, err := os.Lstat(parent)
	if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 || !ownedByCaller(dir) {
		return bad("private scratch directory")
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := guard(ctx); err != nil {
			return ErrCapture
		}
		now, err := os.Lstat(source)
		if err != nil || !os.SameFile(src, now) || !now.Mode().IsRegular() || now.Mode().Perm() != 0600 || now.Size() > maxBytes {
			return ErrCapture
		}
		current, err := os.Lstat(parent)
		if err != nil || !os.SameFile(dir, current) || current.Mode().Perm() != 0700 {
			return ErrCapture
		}
		return nil
	}
	if err := check(); err != nil {
		return Image{}, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(dest + suffix); !os.IsNotExist(err) {
			return bad("pre-existing scratch sidecar")
		}
	}
	f, err := os.OpenFile(dest, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return bad("new scratch file")
	}
	created, err := f.Stat()
	if err != nil {
		f.Close()
		os.Remove(dest)
		return bad("scratch identity")
	}
	if err := f.Close(); err != nil {
		os.Remove(dest)
		return bad("scratch close")
	}
	success := false
	defer func() {
		if !success {
			// Never remove an unknown/replaced file.
			if now, err := os.Lstat(dest); err == nil && os.SameFile(created, now) {
				// Dedicated destination names were checked absent before
				// opening SQLite. Only remove private files SQLite created.
				if current, e := os.Lstat(parent); e == nil && os.SameFile(dir, current) {
					for _, suffix := range []string{"-wal", "-shm", "-journal"} {
						if info, e := os.Lstat(dest + suffix); e == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && ownedByCaller(info) {
							_ = os.Remove(dest + suffix)
						}
					}
				}
				_ = os.Remove(dest)
			}
		}
	}()
	tls := libc.NewTLS()
	defer tls.Close()
	from, err := openOnlineDB(tls, source, sqlite.SQLITE_OPEN_READONLY|sqlite.SQLITE_OPEN_FULLMUTEX|sqlite.SQLITE_OPEN_NOFOLLOW)
	if err != nil {
		return Image{}, err
	}
	defer func() { sqlite.Xsqlite3_close_v2(tls, from) }()
	to, err := openOnlineDB(tls, dest, sqlite.SQLITE_OPEN_READWRITE|sqlite.SQLITE_OPEN_FULLMUTEX|sqlite.SQLITE_OPEN_NOFOLLOW)
	if err != nil {
		return Image{}, err
	}
	closed := false
	defer func() {
		if !closed {
			sqlite.Xsqlite3_close_v2(tls, to)
		}
	}()
	name, err := libc.CString("main")
	if err != nil {
		return bad("database name")
	}
	defer libc.Xfree(tls, name)
	// No unbounded SQLite busy handler. Every busy/locked return passes
	// through the cancellable loop and the caller's resource guard.
	b := sqlite.Xsqlite3_backup_init(tls, to, name, from, name)
	if b == 0 {
		return bad("backup init")
	}
	finished := false
	defer func() {
		if !finished {
			sqlite.Xsqlite3_backup_finish(tls, b)
		}
	}()
	for {
		if err := check(); err != nil {
			return Image{}, err
		}
		rc := sqlite.Xsqlite3_backup_step(tls, b, 32)
		now, e := os.Lstat(dest)
		if e != nil || !os.SameFile(created, now) || now.Size() > maxBytes {
			return bad("scratch size or identity")
		}
		switch rc {
		case sqlite.SQLITE_DONE:
			finishRC := sqlite.Xsqlite3_backup_finish(tls, b)
			finished = true
			if finishRC != sqlite.SQLITE_OK {
				return bad("backup finish")
			}
			if sqlite.Xsqlite3_close_v2(tls, to) != sqlite.SQLITE_OK {
				return bad("destination close")
			}
			closed = true
			if err := check(); err != nil {
				return Image{}, err
			}
			// A detached image must be self-contained, never depend on a WAL.
			for _, suffix := range []string{"-wal", "-shm", "-journal"} {
				if _, e := os.Lstat(dest + suffix); !os.IsNotExist(e) {
					return bad("unexpected scratch sidecar")
				}
			}
			out, e := os.OpenFile(dest, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
			if e != nil {
				return bad("detached open")
			}
			info, e := out.Stat()
			if e != nil || !os.SameFile(created, info) {
				out.Close()
				return bad("detached identity")
			}
			im, _, e := image(ctx, out, info.Size(), maxBytes)
			closeErr := out.Close()
			if e != nil || closeErr != nil {
				return bad("detached image verification")
			}
			if err := check(); err != nil {
				return Image{}, err
			}
			success = true
			return im, nil
		case sqlite.SQLITE_OK:
			// A finite number of pages per step; allow a writer between steps.
			runtime.Gosched()
		case sqlite.SQLITE_BUSY, sqlite.SQLITE_LOCKED:
			timer := time.NewTimer(10 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return Image{}, ctx.Err()
			case <-timer.C:
			}
		default:
			return bad(fmt.Sprintf("SQLite backup status %d", rc))
		}
	}
}

func ownedByCaller(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid())
}

func openOnlineDB(tls *libc.TLS, path string, flags int32) (uintptr, error) {
	name, err := libc.CString(path)
	if err != nil {
		return 0, ErrCapture
	}
	defer libc.Xfree(tls, name)
	// The generated SQLite library writes the out handle synchronously.
	// Pin the Go allocation for the duration of that call.
	var ptr = new(uintptr)
	var pin runtime.Pinner
	pin.Pin(ptr)
	defer pin.Unpin()
	rc := sqlite.Xsqlite3_open_v2(tls, name, uintptr(unsafe.Pointer(ptr)), flags, 0)
	if rc != sqlite.SQLITE_OK || *ptr == 0 {
		if *ptr != 0 {
			sqlite.Xsqlite3_close_v2(tls, *ptr)
		}
		return 0, fmt.Errorf("%w: SQLite open status %d", ErrCapture, rc)
	}
	return *ptr, nil
}
