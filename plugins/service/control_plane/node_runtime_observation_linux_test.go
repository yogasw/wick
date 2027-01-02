//go:build linux && !android

package main

import "testing"

func TestNativeRuntimeCodesDoNotConflateRestoreOrMatch(t *testing.T) {
	if physicalRuntimeCode(false, "Ready") != "off" || physicalRuntimeCode(true, "Ready") != "cycle-verified" {
		t.Fatal("a successful cycle must not imply a new incremental receipt")
	}
	for status, want := range map[string]string{
		"R2 download · 8/154 verified chunks · 123/456 bytes":  "downloading",
		"R2 downloaded · waiting for protected memory scratch": "waiting-scratch",
		"Waiting for private R2 restore disk space":            "waiting-disk",
		"Waiting for verified Join recovery trust":             "waiting-trust",
		"R2 snapshot verified · Gate acknowledgement pending":  "awaiting-ack",
		"R2 snapshot verified · awaiting approved import":      "snapshot-validated",
		"Restore approval not verified":                        "scope-mismatch",
		"/private/untrusted/error":                             "retry",
	} {
		if got := restoreRuntimeCode(true, status); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
}

// Every code the node can emit must be in the shared runtime-status.json.
func TestNativeRuntimeCodesAreInSharedList(t *testing.T) {
	for _, st := range []string{"", "Waiting for owner", "Setup required", "Applying approved key", "Verifying recovery", "Syncing changes", "Ready", "Sync paused", "Review baseline layout", physicalStatusRebaseline} {
		for _, on := range []bool{false, true} {
			if c := physicalRuntimeCode(on, st); runtimeCode("physicalDelta", c, "") != c {
				t.Fatalf("physical code %q missing from sync/runtime-status.json", c)
			}
		}
	}
	for _, st := range []string{"", "R2 snapshot verified · Gate acknowledgement pending", "R2 snapshot verified", "R2 download · 1", "memory scratch", "disk space", "SQLite integrity", "scope mismatch", "recovery trust", "restore approval", "manifest", "R2 recovery envelope ready", "recovery envelope", "other"} {
		for _, on := range []bool{false, true} {
			if c := restoreRuntimeCode(on, st); runtimeCode("r2Restore", c, "") != c {
				t.Fatalf("restore code %q missing from sync/runtime-status.json", c)
			}
		}
	}
	if runtimeCode("logicalSync", "off", "") != "off" || runtimeCode("physicalDelta", "bogus", "starting") != "starting" {
		t.Fatal("shared list lookup broken")
	}
}

func TestNativeRuntimeReportsLegacySync(t *testing.T) {
	cfg := map[string]string{}
	c := newPairingController(func(k string) string { return cfg[k] }, nil)
	if got := c.nativeRuntimeObservation().LegacySync; got != "off" {
		t.Fatalf("empty legacy_sync_loop must report off, got %q", got)
	}
	cfg[cfgLegacySyncLoop] = "true"
	if got := c.nativeRuntimeObservation().LegacySync; got != "on" {
		t.Fatalf("legacy_sync_loop=true must report on, got %q", got)
	}
}
