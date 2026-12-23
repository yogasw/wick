//go:build linux && !android

package main

import (
	"context"
	"github.com/yogasw/wick/pkg/sqlitelifecycle"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProductionCoordinatedCoreSourceLease(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "synthetic.sqlite")
	if err := os.WriteFile(source, make([]byte, 256), 0600); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(source, &st); err != nil {
		t.Fatal(err)
	}
	p := nodeBaselinePolicy{Capture: snapshot.FullBaselineRequest{Source: source}, SourceDevice: st.Dev, SourceInode: st.Ino, SourceUID: st.Uid}
	called := 0
	var saved func(context.Context) error
	run := func(c context.Context, check func(context.Context) error) error {
		called++
		saved = check
		if err := check(c); err != nil {
			return err
		}
		for _, acquire := range []func(context.Context, string) (*sqlitelifecycle.Lease, error){sqlitelifecycle.AcquireMigrationIfProvisioned, sqlitelifecycle.AcquireReplacement} {
			deadline, cancel := context.WithTimeout(c, 50*time.Millisecond)
			l, err := acquire(deadline, source)
			cancel()
			if l != nil {
				l.Close()
				t.Fatal("exclusive core lease acquired during capture")
			}
			if err == nil {
				t.Fatal("expected exclusive lease denial")
			}
		}
		return check(c)
	}
	if err := withCoordinatedCoreSourceLease(ctx, p, run); err == nil || called != 0 {
		t.Fatal("unprovisioned source admitted")
	}
	if err := sqlitelifecycle.Provision(source); err != nil {
		t.Fatal(err)
	}
	if err := withCoordinatedCoreSourceLease(ctx, p, run); err == nil || called != 0 {
		t.Fatal("source admitted without active integrated core")
	}
	core, err := sqlitelifecycle.AcquireCoreIfProvisioned(ctx, source)
	if err != nil || core == nil {
		t.Fatalf("synthetic core lease: %v", err)
	}
	defer core.Close()
	wrong := p
	wrong.SourceInode++
	if err := withCoordinatedCoreSourceLease(ctx, wrong, run); err == nil || called != 0 {
		t.Fatal("wrong signed inode admitted")
	}
	if err := withCoordinatedCoreSourceLease(ctx, p, run); err != nil || called != 1 {
		t.Fatalf("coordinated lease: calls=%d err=%v", called, err)
	}
	if saved == nil || saved(ctx) == nil {
		t.Fatal("recheck remains valid after release")
	}
}
