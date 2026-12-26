//go:build linux && !android

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestControlPlaneProbeChecksExactInstalledCapability(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fixture")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	probe := func() error {
		file, err := os.Open(bin)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		return probeControlPlaneBinary(context.Background(), file)
	}
	t.Setenv("DATABASE_URL", "protected-fixture")
	write("test \"$*\" = 'node pairing-capabilities' && test -z \"$DATABASE_URL\" && ! read -r token && echo wick-control-plane-pair-token-v1")
	if err := probe(); err != nil {
		t.Fatal(err)
	}
	write("echo old-version")
	if err := probe(); err == nil {
		t.Fatal("old plugin recognized as supported")
	}
	write("printf '%s' '" + strings.Repeat("x", 300) + "'")
	if err := probe(); err == nil {
		t.Fatal("oversized capability reply accepted")
	}
}

func TestControlPlaneTermuxMarkerFailsClosed(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "/data/data/com.termux/files/usr")
	if localSetupPlatformSupported() {
		t.Fatal("Termux Linux-target build reported supported")
	}
}

func TestControlPlanePairDoesNotAcceptTokenFlag(t *testing.T) {
	cmd := pluginControlPlanePairCmd()
	cmd.SetArgs([]string{"--token=wickpair1.synthetic_fixture"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	if err == nil || strings.Contains(err.Error(), "synthetic_fixture") {
		t.Fatal("pairing token accepted or echoed")
	}
}
