//go:build linux

package snapshot

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

func verifyMemoryScratch(path string) error {
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return fmt.Errorf("verify snapshot staging filesystem: %w", err)
	}
	if fs.Type != unix.TMPFS_MAGIC {
		return errors.New("snapshot plaintext staging requires a trusted tmpfs mount")
	}
	return nil
}
