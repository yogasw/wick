//go:build linux && !android

// Package sqlitelifecycle coordinates cooperating native Wick core processes.
// Provision only after stopping old/unintegrated clients. Not a filesystem MAC.
package sqlitelifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"golang.org/x/sys/unix"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type marker struct {
	Version  int
	PathHash string
	Dev, Ino uint64
	UID      uint32
}
type Lease struct {
	path, dir string
	identity  marker
	locks     []*os.File
	snapshot  bool
}

func dbPath(dsn string) (string, error) {
	if dsn == "" || dsn == ":memory:" {
		return "", nil
	}
	if strings.HasPrefix(dsn, "file:") {
		u, e := url.Parse(dsn)
		if e != nil {
			return "", e
		}
		if u.Query().Get("mode") == "memory" || u.Opaque == ":memory:" || u.Path == ":memory:" {
			return "", nil
		}
		if u.Host != "" && u.Host != "localhost" {
			return "", fmt.Errorf("unsupported SQLite host")
		}
		dsn = u.Path
		if dsn == "" {
			dsn, e = url.PathUnescape(u.Opaque)
			if e != nil {
				return "", e
			}
		}
	} else {
		dsn = strings.SplitN(dsn, "?", 2)[0]
	}
	if dsn == "" {
		return "", nil
	}
	return filepath.Abs(dsn)
}
func markerDir(path string) string {
	h := sha256.Sum256([]byte(path))
	return filepath.Join(filepath.Dir(path), fmt.Sprintf(".wick-source-lifecycle-%x", h[:16]))
}
func stat(path string, dir bool) (unix.Stat_t, error) {
	var s unix.Stat_t
	if e := unix.Lstat(path, &s); e != nil {
		return s, e
	}
	typ := uint32(unix.S_IFREG)
	if dir {
		typ = unix.S_IFDIR
	}
	if s.Mode&unix.S_IFMT != typ || s.Uid != uint32(os.Geteuid()) || s.Mode&0077 != 0 || (!dir && s.Nlink != 1) {
		return s, fmt.Errorf("source lifecycle path not private and owned")
	}
	return s, nil
}
func current(path string) (marker, error) {
	canonical, e := filepath.EvalSymlinks(path)
	if e != nil || canonical != path {
		return marker{}, fmt.Errorf("source lifecycle requires canonical existing path")
	}
	if _, e = stat(filepath.Dir(path), true); e != nil {
		return marker{}, e
	}
	s, e := stat(path, false)
	if e != nil {
		return marker{}, e
	}
	return marker{1, fmt.Sprintf("%x", sha256.Sum256([]byte(path))), uint64(s.Dev), s.Ino, s.Uid}, nil
}
func openFile(path string) (*os.File, error) {
	fd, e := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), path)
	if e = verifyFile(f); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}
func verifyFile(f *os.File) error {
	s, e := stat(f.Name(), false)
	if e != nil {
		return e
	}
	var held unix.Stat_t
	if e = unix.Fstat(int(f.Fd()), &held); e != nil {
		return e
	}
	if s.Dev != held.Dev || s.Ino != held.Ino {
		return fmt.Errorf("lifecycle lock changed")
	}
	return nil
}
func readMarker(dir string) (marker, error) {
	if _, e := stat(dir, true); e != nil {
		return marker{}, e
	}
	f, e := openFile(filepath.Join(dir, "marker.json"))
	if e != nil {
		return marker{}, e
	}
	defer f.Close()
	var m marker
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if e = d.Decode(&m); e != nil {
		return m, e
	}
	return m, nil
}

// Provision explicitly creates the marker for a stopped, existing private database.
// It never repairs/rebinds an existing marker.
func Provision(path string) error {
	p, e := dbPath(path)
	if e != nil {
		return e
	}
	m, e := current(p)
	if e != nil {
		return e
	}
	dir := markerDir(p)
	if e = os.Mkdir(dir, 0700); e != nil {
		return e
	}
	// Partial creation deliberately denies subsequent opens: operator recovery required.
	for _, name := range []string{"identity.lock", "migration.lock", "core-presence.lock", "marker.json"} {
		f, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		if name == "marker.json" {
			e = json.NewEncoder(f).Encode(m)
		}
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
	}
	for _, p := range []string{dir, filepath.Dir(dir)} {
		f, e := os.Open(p)
		if e != nil {
			return e
		}
		e = f.Sync()
		f.Close()
		if e != nil {
			return e
		}
	}
	return nil
}
func lock(ctx context.Context, f *os.File, mode int) error {
	for {
		e := unix.Flock(int(f.Fd()), mode|unix.LOCK_NB)
		if e == nil {
			return nil
		}
		if e != unix.EWOULDBLOCK {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
func (l *Lease) Close() error {
	var err error
	for i := len(l.locks) - 1; i >= 0; i-- {
		if e := l.locks[i].Close(); e != nil {
			err = e
		}
	}
	l.locks = nil
	return err
}
func (l *Lease) Path() string { return l.path }
func (l *Lease) Recheck(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if len(l.locks) == 0 {
		return fmt.Errorf("closed lifecycle lease")
	}
	m, e := current(l.path)
	if e != nil {
		return e
	}
	stored, e := readMarker(l.dir)
	if e != nil {
		return e
	}
	if stored != m || m != l.identity {
		return fmt.Errorf("lifecycle source identity changed")
	}
	for _, f := range l.locks {
		if e = verifyFile(f); e != nil {
			return e
		}
	}
	if l.snapshot {
		f, e := openFile(filepath.Join(l.dir, "core-presence.lock"))
		if e != nil {
			return e
		}
		defer f.Close()
		e = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if e != unix.EWOULDBLOCK {
			return fmt.Errorf("integrated core presence not proven")
		}
	}
	return nil
}
func acquire(ctx context.Context, dsn, kind string, optional bool) (*Lease, error) {
	p, e := dbPath(dsn)
	if e != nil {
		return nil, e
	}
	if p == "" {
		if optional {
			return nil, nil
		}
		return nil, fmt.Errorf("file database required")
	}
	dir := markerDir(p)
	if resolved, x := filepath.EvalSymlinks(p); x == nil && resolved != p {
		if _, x = os.Lstat(markerDir(resolved)); !os.IsNotExist(x) {
			return nil, fmt.Errorf("activated SQLite source alias rejected")
		}
	}
	if _, e = os.Lstat(dir); os.IsNotExist(e) && optional {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	m, e := readMarker(dir)
	if e != nil {
		return nil, e
	}
	l := &Lease{path: p, dir: dir, identity: m, snapshot: kind == "snapshot"}
	success := false
	defer func() {
		if !success {
			l.Close()
		}
	}()
	names := []string{"identity.lock"}
	modes := []int{unix.LOCK_SH}
	switch kind {
	case "core":
		names = append(names, "core-presence.lock")
		modes = append(modes, unix.LOCK_SH)
	case "snapshot":
		names = append(names, "migration.lock")
		modes = append(modes, unix.LOCK_SH)
	case "migration":
		names = append(names, "migration.lock")
		modes = append(modes, unix.LOCK_EX)
	case "replacement":
		modes[0] = unix.LOCK_EX
	}
	for i, n := range names {
		f, e := openFile(filepath.Join(dir, n))
		if e != nil {
			return nil, e
		}
		l.locks = append(l.locks, f)
		if e = lock(ctx, f, modes[i]); e != nil {
			return nil, e
		}
	}
	if e = l.Recheck(ctx); e != nil {
		return nil, e
	}
	success = true
	return l, nil
}
func AcquireCoreIfProvisioned(ctx context.Context, dsn string) (*Lease, error) {
	return acquire(ctx, dsn, "core", true)
}
func AcquireMigrationIfProvisioned(ctx context.Context, dsn string) (*Lease, error) {
	return acquire(ctx, dsn, "migration", true)
}
func AcquireSnapshot(ctx context.Context, path string) (*Lease, error) {
	return acquire(ctx, path, "snapshot", false)
}
func AcquireReplacement(ctx context.Context, path string) (*Lease, error) {
	return acquire(ctx, path, "replacement", false)
}
