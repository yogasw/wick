package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// A concurrent manual start writes a new live PID before the requested
// tableflip child is ready. Waiting on that PID alone used to report a
// successful deploy even when no handover had completed.
func TestWaitSuccessorRejectsLivePIDWithoutHandoverReceipt(t *testing.T) {
	dir := t.TempDir()
	p := Paths{Dir: dir, PIDFile: filepath.Join(dir, "run.pid")}
	if err := os.WriteFile(p.PIDFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := WaitSuccessor(p, "wick-agent", os.Getpid()+1, time.Millisecond)
	if !errors.Is(err, ErrReloadTimeout) {
		t.Fatalf("WaitSuccessor error = %v, want %v", err, ErrReloadTimeout)
	}
}

func TestServingPIDRecoversStaleLaunchRegistration(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	p := Paths{Dir: dir, PIDFile: filepath.Join(dir, "run.pid"), ExePath: exe}
	if !matchesDaemonBinary(p, os.Getpid()) {
		t.Skip("platform cannot verify this process executable")
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writePID(p.PIDFile, 99999999); err != nil {
		t.Fatal(err)
	}
	if err := writePID(filepath.Join(dir, "agents", "wick.pid"), os.Getpid()); err != nil {
		t.Fatal(err)
	}
	st, err := Check(p)
	if err != nil || !st.Running || st.PID != os.Getpid() {
		t.Fatalf("serving daemon not recovered: %+v, %v", st, err)
	}
	p.ExePath = filepath.Join(dir, "unrelated")
	st, err = Check(p)
	if err != nil || st.Running {
		t.Fatalf("unverified PID adopted: %+v, %v", st, err)
	}
}

func TestWaitSuccessorReadsAgentsReceipt(t *testing.T) {
	dir := t.TempDir()
	p := Paths{Dir: dir, PIDFile: filepath.Join(dir, "run.pid")}
	if err := writePID(p.PIDFile, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(agents, "handover-last.json")
	go func() {
		time.Sleep(30 * time.Millisecond)
		data := []byte(`{"ok":true,"pid":` + strconv.Itoa(os.Getpid()) + `,"at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`)
		_ = os.WriteFile(receipt, data, 0o644)
	}()
	pid, err := WaitSuccessor(p, "wick-agent-test", os.Getpid()+1, 3*time.Second)
	if err != nil || pid != os.Getpid() {
		t.Fatalf("wait successor: pid=%d err=%v", pid, err)
	}
}
