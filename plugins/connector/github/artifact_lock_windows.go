//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// Closing the handle releases the locked byte, including on process exit.
func tryArtifactStageLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
