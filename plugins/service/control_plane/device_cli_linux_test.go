//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestDeviceVersionFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	noteDeviceVersion(dir, "0.1.9+abc1234", &nodeclient.DeviceTargets{CoreRef: "0.1.10", PluginRef: "def5678"})
	v := readDeviceVersion(dir)
	if v.CoreVersion != "0.1.9+abc1234" || v.CoreCommit != "abc1234" || v.Targets.CoreRef != "0.1.10" || v.At.IsZero() {
		t.Fatalf("version = %+v", v)
	}
	if fi, err := os.Stat(filepath.Join(dir, deviceVersionFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", fi, err)
	}
	noteDeviceVersion("relative", "x", nil) // never writes outside an absolute state dir
	if _, err := os.Stat("relative"); err == nil {
		t.Fatal("relative dir written")
	}
}

func TestRepairReportNamesVersionGap(t *testing.T) {
	v := deviceVersion{CoreVersion: "0.1.9", Targets: nodeclient.DeviceTargets{CoreRef: "0.1.10"}}
	r := repairReport(nodeclient.BackupV2Report{State: "verified", Verified: true}, v, "abc1234")
	if r.State != "needs_update" || r.Reason != "repair_needs_update" || !strings.Contains(r.Detail, "core 0.1.9 -> 0.1.10") {
		t.Fatalf("report = %+v", r)
	}
	v.Targets.CoreRef = "0.1.9"
	r = repairReport(nodeclient.BackupV2Report{State: "verified", Verified: true}, v, "abc1234")
	if r.State != "verified" || !strings.HasPrefix(r.Detail, "repair: versions match") {
		t.Fatalf("report = %+v", r)
	}
}

func TestDeviceChecksActionable(t *testing.T) {
	dir := t.TempDir()
	cred := filepath.Join(dir, "key")
	if err := os.WriteFile(cred, []byte("k"), 0o600); err != nil || os.Chmod(cred, 0o644) != nil {
		t.Fatal(err)
	}
	now := time.Now()
	checks := deviceChecks(pairingStatus{Credential: cred}, deviceVersion{}, "", backupV2Status{State: "failed", Reason: "backup_v2_upload_failed"}, twoWayStatus{}, now)
	var out bytes.Buffer
	if code := printDeviceChecks(&out, checks, pairingStatus{}); code != deviceExitUnpaired {
		t.Fatalf("code = %d", code)
	}
	for _, want := range []string{"FAIL pairing", "pair with a new Gate token", "chmod 600", "last backup failed: backup_v2_upload_failed", "control_plane resync"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
	if err := os.Chmod(cred, 0o600); err != nil {
		t.Fatal(err)
	}
	s := pairingStatus{Enrolled: true, NodeID: "node-a", Credential: cred}
	checks = deviceChecks(s, deviceVersion{CoreVersion: "0.1.9", At: now}, "abc1234", backupV2Status{State: "verified", LastSuccessAt: now.Add(-time.Hour)}, twoWayStatus{Head: "h1"}, now)
	out.Reset()
	if code := printDeviceChecks(&out, checks, s); code != deviceExitOK {
		t.Fatalf("code = %d\n%s", code, out.String())
	}
}

func TestRunDeviceUnpairedExitsThree(t *testing.T) {
	dir := t.TempDir()
	called := false
	old := runDeviceNode
	runDeviceNode = func(context.Context, []string, io.Writer) error { called = true; return nil }
	defer func() { runDeviceNode = old }()
	var out bytes.Buffer
	code := runDevice(context.Background(), "repair", deviceOptions{state: filepath.Join(dir, "state"), credential: filepath.Join(dir, "cred")}, &out)
	if code != deviceExitUnpaired || called || !strings.Contains(out.String(), "not paired") {
		t.Fatalf("code=%d called=%v out=%s", code, called, out.String())
	}
}
