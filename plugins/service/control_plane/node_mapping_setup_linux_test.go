//go:build linux && !android

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestMappingSetupExecutesPinnedCoreDescriptor(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	binary := filepath.Join(dir, "core")
	body := []byte("#!/bin/sh\n[ \"$1\" = plugin ] && [ \"$2\" = control-plane-prepare-replica ] && [ \"$3\" = --trust-file ] && [ \"$5\" = --draft ] && [ \"$7\" = --proposal ]\n")
	if e := os.WriteFile(binary, body, 0700); e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(body)
	p := mappingSetupProfile{CoreBinary: binary, CoreSHA256: hex.EncodeToString(sum[:]), Trust: filepath.Join(dir, "trust"), Draft: filepath.Join(dir, "draft"), Proposal: filepath.Join(dir, "proposal"), Approval: filepath.Join(dir, "approval")}
	if e := verifiedCoreHook(t.Context(), p, false); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := verifiedCoreHook(t.Context(), p, false); e == nil {
		t.Fatal("replaced core executable accepted")
	}
}
