//go:build !windows

package plugin

import (
	"os"
	"syscall"
)

func tryStandaloneLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
