//go:build !windows

package main

import (
	"os"
	"syscall"
)

// Match the existing Wick standalone lock's non-blocking advisory semantics.
func tryArtifactStageLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
