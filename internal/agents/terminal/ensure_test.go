package terminal

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/agents/provider/managedbin"
)

type fakeBins struct {
	mu        sync.Mutex
	path      string
	installs  int
	startErr  error
	failJob   string
	installTo string
}

func (f *fakeBins) CurrentPath(string) (string, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.path, "v1.0.0", f.path != ""
}

func (f *fakeBins) StartInstall(string, string, bool) (*managedbin.JobInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installs++
	if f.startErr != nil {
		return nil, f.startErr
	}
	if f.installTo != "" {
		f.path = f.installTo
	}
	return &managedbin.JobInfo{ID: "job-1"}, nil
}

func (f *fakeBins) Status(string) (managedbin.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failJob != "" {
		return managedbin.Status{Job: &managedbin.JobInfo{ID: "job-1", Phase: managedbin.PhaseError, Error: f.failJob}}, nil
	}
	return managedbin.Status{Job: &managedbin.JobInfo{ID: "job-1", Phase: managedbin.PhaseDownload}}, nil
}

func withFake(t *testing.T, f *fakeBins, onPath string) {
	t.Helper()
	oldB, oldP, oldL := ensureBins, ensurePoll, lookPathBin
	ensureBins, ensurePoll = f, time.Millisecond
	lookPathBin = func(string) (string, error) {
		if onPath == "" {
			return "", errors.New("not found")
		}
		return onPath, nil
	}
	t.Cleanup(func() { ensureBins, ensurePoll, lookPathBin = oldB, oldP, oldL })
}

func TestEnsureGottyUsesCurrent(t *testing.T) {
	f := &fakeBins{path: "/data/gotty"}
	withFake(t, f, "/usr/bin/gotty")
	p, err := EnsureGotty(context.Background())
	if err != nil || p != "/data/gotty" || f.installs != 0 {
		t.Fatalf("p=%q err=%v installs=%d", p, err, f.installs)
	}
}

func TestEnsureGottyDownloadsWhenMissing(t *testing.T) {
	f := &fakeBins{installTo: "/data/gotty"}
	withFake(t, f, "")
	p, err := EnsureGotty(context.Background())
	if err != nil || p != "/data/gotty" || f.installs != 1 {
		t.Fatalf("p=%q err=%v installs=%d", p, err, f.installs)
	}
}

func TestEnsureGottyFailedDownloadFallsBackToPath(t *testing.T) {
	f := &fakeBins{failJob: "network down"}
	withFake(t, f, "/usr/bin/gotty")
	p, err := EnsureGotty(context.Background())
	if err != nil || p != "/usr/bin/gotty" {
		t.Fatalf("p=%q err=%v", p, err)
	}
}

func TestEnsureGottyFailedDownloadNoPath(t *testing.T) {
	f := &fakeBins{startErr: errors.New("data dir unknown")}
	withFake(t, f, "")
	_, err := EnsureGotty(context.Background())
	if !errors.Is(err, errNoGotty) || !strings.Contains(err.Error(), "data dir unknown") {
		t.Fatalf("err=%v", err)
	}
}

func TestEnsureGottyWaitsForRunningJob(t *testing.T) {
	f := &fakeBins{startErr: managedbin.ErrJobRunning}
	withFake(t, f, "")
	go func() {
		time.Sleep(10 * time.Millisecond)
		f.mu.Lock()
		f.path = "/data/gotty"
		f.mu.Unlock()
	}()
	p, err := EnsureGotty(context.Background())
	if err != nil || p != "/data/gotty" {
		t.Fatalf("p=%q err=%v", p, err)
	}
}

func TestEnsureGottyContextEnds(t *testing.T) {
	f := &fakeBins{}
	withFake(t, f, "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if _, err := EnsureGotty(ctx); !errors.Is(err, errGottyWait) {
		t.Fatalf("err=%v", err)
	}
}
