//go:build linux && !android

package main

import "testing"

func TestR2JoinScratchRequiresExactNoswapMount(t *testing.T) {
	mount := "52 31 0:42 / /private/r2 rw,nosuid,nodev,noexec - tmpfs tmpfs rw,size=262144k,noswap"
	for _, path := range []string{"/private", "/private/r2/child", "/dev/shm"} {
		if r2NoswapMount(mount, path) {
			t.Fatal("unrelated mount accepted", path)
		}
	}
	if !r2NoswapMount(mount, "/private/r2") {
		t.Fatal("exact private noswap mount rejected")
	}
	if r2NoswapMount("52 31 0:42 / /private/r2 rw,nosuid,nodev,noexec - tmpfs tmpfs rw,size=262144k", "/private/r2") {
		t.Fatal("swap-capable tmpfs accepted")
	}
}
