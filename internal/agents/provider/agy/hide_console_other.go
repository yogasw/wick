//go:build !windows

package agy

import "os/exec"

func hideConsole(*exec.Cmd) {}
