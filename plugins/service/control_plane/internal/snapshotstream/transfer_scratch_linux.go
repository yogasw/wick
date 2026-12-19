//go:build linux

package snapshotstream

import (
	"errors"
	"golang.org/x/sys/unix"
)

func checkTransferScratch(dir string) error {
	var stat unix.Statfs_t
	if unix.Statfs(dir, &stat) != nil || stat.Type != unix.TMPFS_MAGIC {
		return errors.New("streaming restore requires a trusted tmpfs staging directory")
	}
	return nil
}
