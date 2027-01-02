package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAwaitingActivationFastWindowThenSlow(t *testing.T) {
	dir := t.TempDir()
	child, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	marker := filepath.Join(dir, rebaselineSourceCompletedFile)
	if err := os.WriteFile(marker, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if e := rebaselineAwaitingActivation(child, "op", now); !rebaselinePollSoon(e) {
		t.Fatalf("fresh completion must poll every minute: %v", e)
	}
	old := now.Add(-rebaselineActivationFastWindow - time.Minute)
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}
	if e := rebaselineAwaitingActivation(child, "op", now); rebaselinePollSoon(e) || e == nil {
		t.Fatalf("stale completion must fall back to the slow cadence: %v", e)
	}
}
