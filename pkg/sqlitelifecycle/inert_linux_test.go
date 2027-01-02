//go:build linux && !android

package sqlitelifecycle

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Core stays inert without the control-plane plugin: an unprovisioned
// database gets no lease, no lock files, no marker and no background work.
func TestCoreInertWithoutControlPlane(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "wick.db")
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	for _, acquire := range []func(context.Context, string) (*Lease, error){AcquireCoreIfProvisioned, AcquireMigrationIfProvisioned} {
		if l, err := acquire(context.Background(), db); err != nil || l != nil {
			t.Fatalf("unprovisioned database got a lease or error: %v", err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("core created control-plane files without the plugin: %d entries", len(entries))
	}
	if runtime.NumGoroutine() > before {
		t.Fatal("core started background work without the plugin")
	}
}
