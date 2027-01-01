//go:build linux && !android

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMirrorFollowerConfigStrict(t *testing.T) {
	h := strings.Repeat("a", 64)
	d, _ := filepath.EvalSymlinks(t.TempDir())
	for _, f := range []string{"receipt.der", "wick.db"} {
		os.WriteFile(filepath.Join(d, f), []byte("x"), 0o600)
	}
	os.Mkdir(filepath.Join(d, "scratch"), 0o700)
	good := `{"format":"wick-control-plane-mirror-follower-v1","workspace":"lab","source_node":"source-a","dataset":"all","key_id":"physical-delta",` +
		`"graph_id":"` + h + `","policy_epoch":1,"root_receipt_sha256":"` + h + `","receipt_public_path":"` + d + `/receipt.der",` +
		`"receipt_fingerprint":"` + h + `","database":"` + d + `/wick.db","scratch":"` + d + `/scratch"}`
	if _, err := parseMirrorFollowerConfig([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"unknown field": strings.Replace(good, `"dataset"`, `"extra":1,"dataset"`, 1),
		"relative db":   strings.Replace(good, d+`/wick.db`, `wick.db`, 1),
		"no epoch":      strings.Replace(good, `"policy_epoch":1`, `"policy_epoch":0`, 1),
		"format":        strings.Replace(good, `-v1`, `-v0`, 1),
	} {
		if _, err := parseMirrorFollowerConfig([]byte(bad)); err == nil {
			t.Fatal("accepted", name)
		}
	}
	if physicalRuntimeCode(true, "Ready") != "cycle-verified" || physicalRuntimeCode(true, "Sync paused") != "paused" || physicalRuntimeCode(true, "Syncing changes") != "syncing" {
		t.Fatal("mirror status does not map to Gate codes")
	}
}
