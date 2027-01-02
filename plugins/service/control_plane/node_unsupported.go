//go:build !linux || android

package main

import (
	"fmt"
	"io"
	"os"
)

func runNodeCLI([]string) int {
	fmt.Fprintln(os.Stderr, "Device pairing is currently supported only on Linux (not Android).")
	return 2
}

func runDeviceCLI(string, []string, io.Writer) int {
	fmt.Fprintln(os.Stderr, "control_plane doctor/repair/resync are supported only on Linux (not Android).")
	return 2
}
