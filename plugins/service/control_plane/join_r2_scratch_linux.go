//go:build linux && !android

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Plaintext scratch root for R2 Join preview and detached rebaseline
// validation. An explicit join_r2_plain_scratch is used as given once it
// passes checkR2ScratchRoot. Empty selects <home>/.local/state/
// wick-control-plane/join-scratch: created 0700 under private parents and
// backed by a private tmpfs the plugin mounts itself (nosuid, nodev, noexec,
// mode 0700, noswap when swap is active). The plugin never mounts over an
// explicit path. r2JoinScratchChecked then applies its unchanged kernel checks
// (tmpfs, flags, noswap mount when swap is active, free space) to either root.

const r2ScratchDefaultName = "join-scratch"

// 512 MiB plaintext cap plus 8 MiB headroom, rounded up. tmpfs allocates
// lazily; the mount holds no memory while the scratch is empty.
const r2ScratchTmpfsSize = "576m"

func defaultR2ScratchPath(home string) string {
	return filepath.Join(home, ".local", "state", "wick-control-plane", r2ScratchDefaultName)
}

// r2ScratchMount mounts the private tmpfs for the default scratch. target is
// /proc/self/fd/N of the already verified directory, so the mount lands on
// that exact inode even if the path is raced. Replaced in tests.
var r2ScratchMount = func(target string, noswap bool) error {
	data := fmt.Sprintf("mode=0700,uid=%d,gid=%d,size=%s", os.Geteuid(), os.Getegid(), r2ScratchTmpfsSize)
	if noswap {
		data += ",noswap"
	}
	return unix.Mount("tmpfs", target, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, data)
}

// r2SwapActive: /proc/swaps holds more than its header line.
func r2SwapActive() (bool, error) {
	swaps, e := os.ReadFile("/proc/swaps")
	if e != nil {
		return false, e
	}
	return len(strings.Split(strings.TrimSpace(string(swaps)), "\n")) != 1, nil
}

// r2ScratchRoot resolves the effective scratch root for this controller.
func (c *pairingController) r2ScratchRoot() (string, error) {
	state, credential, _ := c.pairPaths()
	home, _ := os.UserHomeDir()
	return resolveR2ScratchRoot(strings.TrimSpace(c.cfg(cfgJoinR2Scratch)), home, state, credential)
}

func resolveR2ScratchRoot(configured, home, state, credential string) (string, error) {
	if configured != "" {
		return configured, checkR2ScratchRoot(configured, state, credential)
	}
	if home == "" || !canonicalNodePath(home) {
		return "", fmt.Errorf("join_r2_scratch_home_invalid: home %q is not a canonical absolute path; set join_r2_plain_scratch", home)
	}
	path := defaultR2ScratchPath(home)
	if e := prepareDefaultR2Scratch(home, path); e != nil {
		return "", e
	}
	return path, checkR2ScratchRoot(path, state, credential)
}

// checkR2ScratchRoot holds every root, default or explicit, to the same
// rules: existing directory, canonical (no symlink anywhere), owned by this
// process user, owner-only mode, disjoint from device state and credential.
func checkR2ScratchRoot(path, state, credential string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return fmt.Errorf("join_r2_scratch_not_canonical: %q must be a clean absolute path", path)
	}
	fi, e := os.Lstat(path)
	if e != nil {
		return fmt.Errorf("join_r2_scratch_missing: %s: %v", path, e)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("join_r2_scratch_symlink: %s is a symlink", path)
	}
	if !fi.IsDir() {
		return fmt.Errorf("join_r2_scratch_not_directory: %s", path)
	}
	if !canonicalNodePath(path) {
		return fmt.Errorf("join_r2_scratch_not_canonical: %s resolves through a symlink", path)
	}
	var st unix.Stat_t
	if e = unix.Lstat(path, &st); e != nil {
		return fmt.Errorf("join_r2_scratch_missing: %s: %v", path, e)
	}
	if st.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("join_r2_scratch_owner: %s is owned by uid %d, need uid %d", path, st.Uid, os.Geteuid())
	}
	if st.Mode&0077 != 0 {
		return fmt.Errorf("join_r2_scratch_not_private: %s has mode %04o, need owner-only (0700)", path, st.Mode&07777)
	}
	if state != "" && !nodePathsDisjoint(path, state) {
		return fmt.Errorf("join_r2_scratch_overlaps_state: %s overlaps device state %s", path, state)
	}
	if credential != "" && (nodePathWithin(credential, path) || nodePathWithin(path, filepath.Dir(credential))) {
		return fmt.Errorf("join_r2_scratch_overlaps_credential: %s overlaps the credential directory %s", path, filepath.Dir(credential))
	}
	return nil
}

// prepareDefaultR2Scratch creates the default root (parents through the same
// private walk device state uses) and mounts a private tmpfs on it when it is
// not one yet. An existing non-tmpfs directory must be empty: the mount must
// never hide files.
func prepareDefaultR2Scratch(home, path string) error {
	parent, e := privatePairParent(home, filepath.Dir(path))
	if e != nil {
		return fmt.Errorf("join_r2_scratch_parent_unsafe: %s: %v", filepath.Dir(path), e)
	}
	defer parent.Close()
	name := filepath.Base(path)
	if e = unix.Mkdirat(int(parent.Fd()), name, 0700); e != nil && !errors.Is(e, unix.EEXIST) {
		return fmt.Errorf("join_r2_scratch_create_failed: %s: %v", path, e)
	}
	fd, e := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(e, unix.ELOOP) || errors.Is(e, unix.ENOTDIR) {
		// O_DIRECTORY|O_NOFOLLOW reports a symlink as ENOTDIR; name it exactly.
		var lst unix.Stat_t
		if unix.Fstatat(int(parent.Fd()), name, &lst, unix.AT_SYMLINK_NOFOLLOW) == nil && lst.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("join_r2_scratch_symlink: %s is a symlink", path)
		}
		return fmt.Errorf("join_r2_scratch_not_directory: %s", path)
	}
	switch {
	case e != nil:
		return fmt.Errorf("join_r2_scratch_missing: %s: %v", path, e)
	}
	dir := os.NewFile(uintptr(fd), path)
	defer dir.Close()
	var st unix.Stat_t
	var fs unix.Statfs_t
	if e = unix.Fstat(fd, &st); e != nil {
		return fmt.Errorf("join_r2_scratch_missing: %s: %v", path, e)
	}
	if st.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("join_r2_scratch_owner: %s is owned by uid %d, need uid %d", path, st.Uid, os.Geteuid())
	}
	if st.Mode&0077 != 0 {
		return fmt.Errorf("join_r2_scratch_not_private: %s has mode %04o, need owner-only (0700)", path, st.Mode&07777)
	}
	if e = unix.Fstatfs(fd, &fs); e != nil {
		return fmt.Errorf("join_r2_scratch_statfs_failed: %s: %v", path, e)
	}
	if fs.Type == unix.TMPFS_MAGIC {
		return nil // mounted earlier; r2JoinScratchChecked verifies its flags
	}
	if names, e := dir.Readdirnames(1); len(names) != 0 || (e != nil && !errors.Is(e, io.EOF)) {
		return fmt.Errorf("join_r2_scratch_not_empty: %s holds files and is not a tmpfs; empty it so the private tmpfs can be mounted", path)
	}
	swap, e := r2SwapActive()
	if e != nil {
		return fmt.Errorf("join_r2_scratch_swap_unknown: /proc/swaps: %v", e)
	}
	if e = r2ScratchMount(fmt.Sprintf("/proc/self/fd/%d", fd), swap); e != nil {
		opts := "nosuid,nodev,noexec,mode=0700"
		if swap {
			opts += ",noswap"
		}
		return fmt.Errorf("join_r2_scratch_mount_failed: private tmpfs (%s) on %s: %v; run the plugin as root or set join_r2_plain_scratch to a prepared private tmpfs", opts, path, e)
	}
	return nil
}

// inspectR2Scratch is the read-only view for rebaseline-status: it never
// creates or mounts anything.
func inspectR2Scratch(path, state, credential string) (string, error) {
	if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
		return "not created yet (created 0700 with a private tmpfs on first use)", nil
	}
	if e := checkR2ScratchRoot(path, state, credential); e != nil {
		return "unsafe (" + e.Error() + ")", e
	}
	var fs unix.Statfs_t
	if unix.Statfs(path, &fs) != nil || fs.Type != unix.TMPFS_MAGIC {
		return "present, tmpfs not mounted yet (mounted on first use)", nil
	}
	return "ready (private tmpfs)", nil
}
