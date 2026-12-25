//go:build linux && !android

package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/pkg/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func TestLocalSetupProbeUsesVerifiedDescriptor(t *testing.T) {
	t.Setenv("WICK_CLI_TOKEN", "secret-synthetic")
	t.Setenv("DATABASE_URL", "secret-synthetic")
	dir := t.TempDir()
	bin := filepath.Join(dir, "fixture")
	good := []byte("#!/bin/sh\ntest \"$*\" = wick-local-setup-capability && test -z \"$WICK_CLI_TOKEN$DATABASE_URL\" && ! read -r unused && echo wick-local-setup-v1\n")
	if err := os.WriteFile(bin, good, 0700); err != nil {
		t.Fatal(err)
	}
	f := connplugin.Found{BinaryPath: bin, Manifest: wickplugin.Manifest{
		ProtoVersion: wickplugin.ProtoVersion, OSArch: []string{runtime.GOOS + "/" + runtime.GOARCH}, SHA256: fmt.Sprintf("%x", sha256.Sum256(good)),
	}}
	opened, err := openSetupService(f)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if err := os.Rename(bin, bin+".old"); err != nil {
		t.Fatal(err)
	}
	bad := []byte("#!/bin/sh\necho wrong-capability\n")
	if err := os.WriteFile(bin, bad, 0700); err != nil {
		t.Fatal(err)
	}
	if err := probeSetupService(context.Background(), opened); err != nil {
		t.Fatal(err)
	}
	if file, err := openSetupService(f); err == nil {
		file.Close()
		t.Fatal("modified file verified using the old hash")
	}
	f.Manifest.SHA256 = fmt.Sprintf("%x", sha256.Sum256(bad))
	openedBad, err := openSetupService(f)
	if err != nil {
		t.Fatal(err)
	}
	defer openedBad.Close()
	if err := probeSetupService(context.Background(), openedBad); err == nil {
		t.Fatal("wrong protocol accepted")
	}
}

func TestLocalSetupRejectsSecretOrUndeclaredConfig(t *testing.T) {
	cfg := []entity.Config{{Key: "state_path"}, {Key: "api_key", IsSecret: true}, {Key: "internal_state", Internal: true}}
	for _, key := range []string{"api_key", "other", "internal_state"} {
		keys := []string{key}
		if _, err := localSetupConfigKeys(&wickplugin.ServiceModule{LocalSetup: &keys, Configs: cfg}); err == nil {
			t.Fatal("accepted non-exportable setting", key)
		}
	}
	keys := []string{"state_path"}
	if _, err := localSetupConfigKeys(&wickplugin.ServiceModule{LocalSetup: &keys, Configs: cfg}); err != nil {
		t.Fatal(err)
	}
}

func TestLocalSetupRejectsTokenAndAgentSession(t *testing.T) {
	for _, args := range [][]string{{"fixture", "wickpair1.synthetic_fixture"}, {"fixture", "--token=wickpair1.synthetic_fixture"}, {"wickpair1.synthetic_fixture"}} {
		cmd := pluginLocalSetupCmd()
		cmd.SetArgs(args)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		if err := cmd.Execute(); err == nil || strings.Contains(err.Error(), "synthetic_fixture") {
			t.Fatal("token accepted or echoed")
		}
	}
	t.Setenv("WICK_GATE_SESSION", "synthetic")
	cmd := pluginLocalSetupCmd()
	cmd.SetArgs([]string{"fixture"})
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "local operator") {
		t.Fatal("non-terminal setup not rejected before accessing service state")
	}
}
