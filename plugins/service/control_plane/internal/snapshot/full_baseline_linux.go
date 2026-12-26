//go:build linux

package snapshot

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func lockBaselineDirectory(root string) (baselineDirectoryLock, error) {
	path := filepath.Join(root, ".wick-baseline.lock")
	// O_NOFOLLOW and strict mode before lock reject arbitrary symlink or
	// non-regular context. A shared dedicated spool root serializes all
	// callers of this capture seam; unrelated writers must not use it.
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, ErrBaselineQuota
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() != 0 {
		f.Close()
		return nil, ErrBaselineQuota
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrBaselineQuota
	}
	return f, nil
}

func fsBaselineBudget(path string) (capacity, available int64, err error) {
	var fs unix.Statfs_t
	if unix.Statfs(path, &fs) != nil || fs.Bsize <= 0 || uint64(fs.Blocks) > math.MaxInt64/uint64(fs.Bsize) || uint64(fs.Bavail) > math.MaxInt64/uint64(fs.Bsize) {
		return 0, 0, ErrBaselineQuota
	}
	return int64(fs.Blocks) * int64(fs.Bsize), int64(fs.Bavail) * int64(fs.Bsize), nil
}

func baselineResourceBudget(spool, scratch string, maxPlain, reserve, spoolQuota, scratchQuota int64) error {
	if verifyMemoryScratch(scratch) != nil {
		return ErrBaselineQuota
	}
	capacity, available, err := fsBaselineBudget(scratch)
	// The configured upper bound is a real mount capacity check, not
	// merely an unchecked claim. The trusted operator must dedicate the
	// mount or quota to capture and protect swap. VACUUM output may grow
	// under concurrent writes, but can never exceed this hard mount cap.
	if err != nil || capacity > scratchQuota || available < maxPlain {
		return ErrBaselineQuota
	}
	_, free, err := fsBaselineBudget(spool)
	if err != nil || free < reserve || reserve > spoolQuota {
		return ErrBaselineQuota
	}
	// A capture may reserve plaintext and ciphertext on the same FS.
	// Independent free-space checks would otherwise count bytes twice.
	var spoolStat, scratchStat unix.Stat_t
	if unix.Stat(spool, &spoolStat) != nil || unix.Stat(scratch, &scratchStat) != nil {
		return ErrBaselineQuota
	}
	if spoolStat.Dev == scratchStat.Dev && (reserve > math.MaxInt64-maxPlain || free < reserve+maxPlain) {
		return ErrBaselineQuota
	}
	dir, err := os.Open(spool)
	if err != nil {
		return ErrBaselineQuota
	}
	defer dir.Close()
	entries, err := dir.ReadDir(257)
	if err != nil && !errors.Is(err, io.EOF) {
		return ErrBaselineQuota
	}
	if len(entries) > 256 {
		return ErrBaselineQuota
	}
	var occupied int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() < 0 || info.Size() > spoolQuota-occupied {
			return ErrBaselineQuota
		}
		occupied += info.Size()
	}
	if occupied > spoolQuota-reserve {
		return ErrBaselineQuota
	}
	return nil
}
