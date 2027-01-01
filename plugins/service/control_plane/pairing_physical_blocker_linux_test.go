//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPhysicalSetupBlockerNamesEachReason(t *testing.T) {
	for _, tc := range []struct {
		s    pairingStatus
		want string
	}{
		{pairingStatus{Busy: true}, "Device lock held"},
		{pairingStatus{Detail: "Protected credential unavailable."}, "Enrollment not verified: Protected credential unavailable."},
		{pairingStatus{Enrolled: true}, "Host Wick version unavailable"},
	} {
		got := physicalSetupBlocker(tc.s)
		if !strings.Contains(got, tc.want) || !strings.Contains(got, "Retrying in 1 minute") {
			t.Fatalf("blocker %+v = %q, want %q", tc.s, got, tc.want)
		}
	}
	if got := physicalSetupBlocker(pairingStatus{Enrolled: true, HeartbeatReady: true}); got != "" {
		t.Fatalf("ready status blocked: %q", got)
	}
}

// A not-yet-ready device (e.g. host version or credential unavailable at
// process start) must retry within a minute, show the exact reason on the
// page and record it for rebaseline-status instead of idling 15 minutes.
func TestPhysicalTickSetupRequiredRetriesSoonAndRecordsReason(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]string{cfgPhysicalRuntime: "true", cfgPairState: state, cfgPairCredential: filepath.Join(root, "missing-credential")}
	c := newPairingController(func(k string) string { return cfg[k] }, nil)
	if delay := c.physicalServiceTick(context.Background()); delay != time.Minute {
		t.Fatalf("delay %v, want 1m", delay)
	}
	status, progress := c.physicalObservation()
	if status != "Setup required" || !strings.HasPrefix(progress, "Enrollment not verified: ") {
		t.Fatalf("page status %q / %q", status, progress)
	}
	obs, err := readPhysicalLoopObservation(state)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Status != "Setup required" || obs.Progress != progress || obs.ReachedSupervisor || obs.CheckedAt == 0 {
		t.Fatalf("loop observation %+v", obs)
	}
}

func TestPhysicalSupervisorReasonPrefersFreshRecord(t *testing.T) {
	state := t.TempDir()
	if got := physicalSupervisorReason(state, 100, nil); got != "" {
		t.Fatalf("clean run reported %q", got)
	}
	if got := physicalSupervisorReason(state, 100, errNodeStateBusy); !strings.HasPrefix(got, "device_lock_busy") {
		t.Fatalf("busy: %q", got)
	}
	if got := physicalSupervisorReason(state, 100, errors.New("some_code: detail /private/path")); got != "supervisor_run_failed: some_code" {
		t.Fatalf("unknown error: %q", got)
	}
	write := func(at int64) {
		raw, _ := json.Marshal(rebaselineSupervisorObservation{CheckedAt: at, Reason: "rebaseline_live_schema_mismatch: synthetic"})
		if err := os.WriteFile(filepath.Join(state, rebaselineSupervisorObservationFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(50) // older than this run: ignored
	if got := physicalSupervisorReason(state, 100, errRebaselinePending); !strings.HasPrefix(got, "rebaseline_pending") {
		t.Fatalf("stale record used: %q", got)
	}
	write(150)
	if got := physicalSupervisorReason(state, 100, errRebaselinePending); got != "rebaseline_live_schema_mismatch: synthetic" {
		t.Fatalf("fresh record: %q", got)
	}
}

type fixtureProvisioningReader struct {
	f   provisioningFixture
	raw []byte
}

func (r fixtureProvisioningReader) read() (verifiedBaselineProvisioning, error) {
	return verifyBaselineProvisioning(r.f.o, r.f.anchor, r.raw)
}
func (r fixtureProvisioningReader) readFacts() (verifiedBaselineProvisioning, error) {
	return verifyBaselineProvisioningFacts(r.f.o, r.f.anchor, r.raw)
}

// An expired-but-authentic root bundle is reported as expired (with the time
// and that rebaseline continues), never as "could not be verified"; a
// tampered one still is, with its specific reason.
func TestObserveProvisionedBaselineExpiredAuthentic(t *testing.T) {
	now := time.Now().Unix()
	f := newProvisioningFixture(t, now-48*3600, now-24*3600)
	dir, err := os.Open(f.o.state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	s := observeProvisionedBaseline(fixtureProvisioningReader{f, f.raw(nil, false)}, dir, false)
	want := "expired at " + time.Unix(f.exp, 0).UTC().Format(time.RFC3339)
	if s.Status != "Backup policy expired" || !strings.Contains(s.Description, want) || !strings.Contains(s.Description, "signed rebaseline continue") || strings.Contains(s.Description, "could not be verified") {
		t.Fatalf("expired status %+v", s)
	}
	bad := observeProvisionedBaseline(fixtureProvisioningReader{f, f.raw(nil, true)}, dir, false)
	if bad.Status != "Review backup policy" || !strings.Contains(bad.Description, "custody signature mismatch") {
		t.Fatalf("tampered status %+v", bad)
	}
	g := newProvisioningFixture(t, now-60, now+600)
	gdir, err := os.Open(g.o.state)
	if err != nil {
		t.Fatal(err)
	}
	defer gdir.Close()
	if fresh := observeProvisionedBaseline(fixtureProvisioningReader{g, g.raw(nil, false)}, gdir, false); fresh.Status != "Policy verified" || strings.Contains(fresh.Description, "expired") {
		t.Fatalf("fresh status %+v", fresh)
	}
}

func TestRebaselineStatusShowsRuntimeLoop(t *testing.T) {
	c, out := testRebaselineCLI(t)
	if err := os.MkdirAll(c.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if e := c.status(nil); e != nil || !strings.Contains(out.String(), "runtime loop: no observation yet") {
		t.Fatalf("no loop record: %v\n%s", e, out)
	}
	raw, _ := json.Marshal(physicalLoopObservation{CheckedAt: time.Now().Unix(), Status: "Setup required", Progress: "Host Wick version unavailable (synthetic). Retrying in 1 minute."})
	if err := os.WriteFile(filepath.Join(c.state, physicalLoopObservationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if e := c.status(nil); e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{`status "Setup required" reached supervisor=false`, "  Host Wick version unavailable (synthetic)", "physical_loop_setup_required: Host Wick version unavailable"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "(stale") {
		t.Fatalf("fresh record reported stale:\n%s", out)
	}
}
