//go:build linux && !android

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolatedHome is the temp HOME every test starts with.
var isolatedHome string

// TestMain isolates every test from the host it runs on. Running the suite as
// root on a real node must never read the root-owned anchors under
// /etc/wick/control-plane or the trust files under the real home: each host
// path is pointed at a private, initially empty temp dir. Tests that need one
// of these files write it there (or override the path/env themselves).
func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

func runIsolated(m *testing.M) int {
	dir, err := os.MkdirTemp("", "cp-host-paths-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "host path isolation:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	etc := filepath.Join(dir, "etc", "wick", "control-plane")
	home := filepath.Join(dir, "home")
	for _, d := range []string{etc, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			fmt.Fprintln(os.Stderr, "host path isolation:", err)
			return 1
		}
	}
	rebaselineSourceAnchorPath = filepath.Join(etc, "rebaseline-source-anchor.json")
	productionAnchorPath = filepath.Join(etc, "baseline-anchor.json")
	mirrorFollowerConfigPath = filepath.Join(etc, "mirror-follower.json")
	// os.UserHomeDir reads $HOME: replica-trust.json, validation-trust.json,
	// the Join trust and pairing state all resolve under it.
	isolatedHome = home
	os.Setenv("HOME", home)
	os.Unsetenv("WICK_REPLICA_TRUST_FILE")
	os.Unsetenv("WICK_VALIDATION_TRUST_FILE")
	return m.Run()
}

// Guard: no test may start with a host path still pointing at the real host.
func TestHostPathsIsolated(t *testing.T) {
	for name, p := range map[string]string{
		"rebaseline source anchor": rebaselineSourceAnchorPath,
		"baseline anchor":          productionAnchorPath,
		"mirror follower config":   mirrorFollowerConfigPath,
	} {
		if strings.HasPrefix(p, "/etc/") {
			t.Fatalf("%s still reads the host path %s", name, p)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || isolatedHome == "" || home != isolatedHome {
		t.Fatalf("HOME not isolated: %q %v", home, err)
	}
}
