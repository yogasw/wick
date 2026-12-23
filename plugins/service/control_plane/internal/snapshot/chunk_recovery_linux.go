//go:build linux

package snapshot

import "golang.org/x/sys/unix"

// Never replace even an empty pre-existing target directory; if the kernel
// or filesystem lacks atomic no-replace rename, refuse installation.
func renameRecoveryExclusive(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
}
