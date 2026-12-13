//go:build linux || android

package main

import (
	"os/exec"
	"syscall"
)

// configureChild prevents Linux/Termux provider processes from surviving an
// unexpected Wick service exit. Explicit stop still uses context cancellation.
func configureChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
