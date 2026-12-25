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
	if got := logicalRuntimeCode(false, true, "", "", ""); got != "waiting-restore" {
		t.Fatal(got)
	}
	if got := logicalRuntimeCode(true, true, "", "Cohort verified", ""); got != "waiting-mapping" {
		t.Fatal(got)
	}
	if got := logicalRuntimeCode(true, true, "Owner mapping installed", "Change applied", "Current component heads attested"); got != "attested" {
		t.Fatal(got)
	}
}
