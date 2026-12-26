//go:build !linux || android

package main

import (
	"fmt"
	"os"
)

func localPairingSettings() *[]string { return nil }

func runLocalPairingSetup(string) int {
	fmt.Fprintln(os.Stderr, "Device pairing is currently supported only on Linux (not Android).")
	return 2
}
