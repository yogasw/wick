//go:build linux && !android

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// lockableStateDir is a device state directory nodeState accepts (0700, no symlinks).
func lockableStateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if e := os.Chmod(dir, 0o700); e != nil {
		t.Fatal(e)
	}
	real, e := filepath.EvalSymlinks(dir)
	if e != nil {
		t.Fatal(e)
	}
	d, l, e := nodeState(real)
	if e != nil {
		t.Skipf("state lock unavailable here: %v", e)
	}
	d.Close()
	l.Close()
	return real
}

// lockingRunner behaves like runNode's first step: it takes the device state
// lock (a new open file, so an in-process holder refuses it) and returns.
func lockingRunner(state string, hold time.Duration, ok *atomic.Int32) func(context.Context, []string, io.Writer) error {
	return func(context.Context, []string, io.Writer) error {
		d, l, e := nodeState(state)
		if e != nil {
			return e
		}
		time.Sleep(hold)
		d.Close()
		l.Close()
		ok.Add(1)
		return nil
	}
}

func setBusyTiming(t *testing.T, window, poll time.Duration) {
	w, p := backupV2BusyWindow, backupV2BusyPoll
	backupV2BusyWindow, backupV2BusyPoll = window, poll
	t.Cleanup(func() { backupV2BusyWindow, backupV2BusyPoll = w, p })
}

func verifiedStatus(t *testing.T, state string) backupV2Status {
	t.Helper()
	st := backupV2Status{State: "verified", Verified: true, Size: 42, Key: "backups/node/obj", SHA256: "abc",
		LastSuccessAt: time.UnixMilli(1_700_000_000_000).UTC(), LastCheckAt: time.UnixMilli(1_700_000_000_000).UTC()}
	if e := writeBackupV2Status(state, st); e != nil {
		t.Fatal(e)
	}
	return st
}

var intentArgs = []string{"backup-v2", "-intent"}

// Self-lock: an in-process protected operation holds the state lock when the
// owner request arrives. The request must wait for it, not fail.
func TestBackupV2IntentSelfLockRetriesUntilFree(t *testing.T) {
	state := lockableStateDir(t)
	want := verifiedStatus(t, state)
	setBusyTiming(t, 5*time.Second, 10*time.Millisecond)
	d, l, e := nodeState(state)
	if e != nil {
		t.Fatal(e)
	}
	go func() { time.Sleep(150 * time.Millisecond); d.Close(); l.Close() }()
	var ok atomic.Int32
	c := newPairingController(func(string) string { return "" }, nil)
	c.runNodeFn = lockingRunner(state, 0, &ok)
	c.runBackupV2IntentArgs(state, intentArgs)
	if ok.Load() != 1 || c.backupV2IntentRetry {
		t.Fatalf("request must run once the lock is free: runs=%d retry=%v", ok.Load(), c.backupV2IntentRetry)
	}
	if got := readBackupV2Status(state); got.State != "verified" || !got.LastSuccessAt.Equal(want.LastSuccessAt) {
		t.Fatalf("verified status must survive a waited-out lock: %+v", got)
	}
}

// A lock held past the window is reported as busy with a reason, never as a
// failed backup, and the last success is kept.
func TestBackupV2IntentBusyIsNotFailed(t *testing.T) {
	state := lockableStateDir(t)
	want := verifiedStatus(t, state)
	setBusyTiming(t, 60*time.Millisecond, 10*time.Millisecond)
	d, l, e := nodeState(state)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	defer l.Close()
	var ok atomic.Int32
	c := newPairingController(func(string) string { return "" }, nil)
	c.runNodeFn = lockingRunner(state, 0, &ok)
	c.runBackupV2IntentArgs(state, intentArgs)
	got := readBackupV2Status(state)
	if got.State != "busy" || got.Reason != "backup_v2_device_busy" || !strings.Contains(got.Detail, errNodeStateBusy.Error()) {
		t.Fatalf("held lock must be reported as busy with a reason: %+v", got)
	}
	if !got.Verified || !got.LastSuccessAt.Equal(want.LastSuccessAt) || got.Key != want.Key || got.Size != want.Size {
		t.Fatalf("busy must keep the last success: %+v", got)
	}
	if !c.backupV2IntentRetry {
		t.Fatal("an unfetched owner request must be retried on the next tick")
	}
	if back := clearBackupV2Busy(got); back.State != "verified" || back.Reason != "" || back.Detail != "" {
		t.Fatalf("clearing busy must restore verified: %+v", back)
	}
	if back := clearBackupV2Busy(backupV2Status{State: "busy"}); back.State != "idle" {
		t.Fatalf("clearing busy without a verified backup: %+v", back)
	}
}

// One Gate wake starts the two-way pull and the owner request together; the
// in-process mutex serializes them instead of one refusing the other.
func TestProtectedNodeRunsSerializeInProcess(t *testing.T) {
	state := lockableStateDir(t)
	setBusyTiming(t, 0, 10*time.Millisecond)
	var ok atomic.Int32
	c := newPairingController(func(string) string { return "" }, nil)
	c.runNodeFn = lockingRunner(state, 50*time.Millisecond, &ok)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = c.runProtectedNode(context.Background(), intentArgs, io.Discard, 0)
		}()
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("run %d refused in-process: %v", i, e)
		}
	}
	if ok.Load() != int32(len(errs)) {
		t.Fatalf("runs=%d", ok.Load())
	}
}

// An error about the owner request (fetch/report/session) must not turn a
// verified backup into failed.
func TestBackupV2IntentErrorKeepsVerified(t *testing.T) {
	state := lockableStateDir(t)
	want := verifiedStatus(t, state)
	c := newPairingController(func(string) string { return "" }, nil)
	c.runNodeFn = func(context.Context, []string, io.Writer) error {
		return errors.New("backup_v2_report_failed: 503")
	}
	c.runBackupV2IntentArgs(state, intentArgs)
	got := readBackupV2Status(state)
	if got.State != "verified" || got.Reason != "" || !got.Verified || !got.LastSuccessAt.Equal(want.LastSuccessAt) {
		t.Fatalf("intent error must keep the verified state: %+v", got)
	}
	if !strings.Contains(got.Detail, "backup_v2_intent_incomplete") || !strings.Contains(got.Detail, "503") {
		t.Fatalf("intent error must be recorded with a reason: %q", got.Detail)
	}
	if c.backupV2IntentRetry {
		t.Fatal("a non-busy error must not be retried every tick")
	}
}

type fakeIntentGate struct {
	req     *nodeclient.BackupV2Intent
	reports []nodeclient.BackupV2Report
}

func (g *fakeIntentGate) BackupV2Intent(context.Context) (*nodeclient.BackupV2Intent, error) {
	return g.req, nil
}
func (g *fakeIntentGate) BackupV2Report(_ context.Context, r nodeclient.BackupV2Report) error {
	g.reports = append(g.reports, r)
	return nil
}

func TestHandleBackupV2StatusIntentNeverRuns(t *testing.T) {
	state := t.TempDir()
	want := verifiedStatus(t, state)
	st := readBackupV2Status(state)
	st.State, st.Reason, st.Detail = "busy", "backup_v2_device_busy", "held"
	_ = writeBackupV2Status(state, st)
	g := &fakeIntentGate{req: &nodeclient.BackupV2Intent{ID: "req-status", Intent: "backup_v2_status"}}
	run := func() error { t.Fatal("Check status must not run a backup"); return nil }
	if e := handleBackupV2Intent(context.Background(), g, state, false, run, io.Discard); e != nil {
		t.Fatal(e)
	}
	if len(g.reports) != 1 {
		t.Fatalf("reports=%d", len(g.reports))
	}
	r := g.reports[0]
	if r.RequestID != "req-status" || r.Intent != "backup_v2_status" || r.State != "verified" || !r.Verified ||
		r.LastSuccessAt != want.LastSuccessAt.UnixMilli() || r.LastCheckAt <= want.LastCheckAt.UnixMilli() {
		t.Fatalf("status report must carry the request id and the refreshed verified status: %+v", r)
	}
	if got := readBackupV2Status(state); got.State != "verified" || got.Size != want.Size {
		t.Fatalf("status file after a status request: %+v", got)
	}
}

func TestHandleBackupV2RunIntent(t *testing.T) {
	state := t.TempDir()
	verifiedStatus(t, state)
	g := &fakeIntentGate{req: &nodeclient.BackupV2Intent{ID: "req-run", Intent: "backup_v2_run", Force: true}}
	runs := 0
	if e := handleBackupV2Intent(context.Background(), g, state, false, func() error { runs++; return nil }, io.Discard); e != nil {
		t.Fatal(e)
	}
	if runs != 1 || len(g.reports) != 1 || g.reports[0].RequestID != "req-run" || g.reports[0].State != "verified" {
		t.Fatalf("run request: runs=%d reports=%+v", runs, g.reports)
	}
	g.reports = nil
	if e := handleBackupV2Intent(context.Background(), g, state, true, func() error { runs++; return nil }, io.Discard); e != nil {
		t.Fatal(e)
	}
	if runs != 1 || len(g.reports) != 1 || g.reports[0].RequestID != "req-run" {
		t.Fatalf("status-only must report without running: runs=%d reports=%+v", runs, g.reports)
	}
}
