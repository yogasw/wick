//go:build !linux && !android

package main

import "os/exec"

func configureChild(*exec.Cmd) {}
