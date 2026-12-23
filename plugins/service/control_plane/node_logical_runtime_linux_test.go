//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProtectedLogicalRuntimeJournalsNoSilentReset(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	scope := strings.Repeat("a", 64)
	j, l, e := openLogicalRuntimeDBs(context.Background(), dir, scope)
	if e != nil {
		t.Fatal(e)
	}
	j.Close()
	l.Close()
	j, l, e = openLogicalRuntimeDBs(context.Background(), dir, scope)
	if e != nil {
		t.Fatal(e)
	}
	j.Close()
	l.Close()
	if e = os.Remove(filepath.Join(dir, "logical-journal-"+scope+".db")); e != nil {
		t.Fatal(e)
	}
	if _, _, e = openLogicalRuntimeDBs(context.Background(), dir, scope); e == nil {
		t.Fatal("missing acknowledged journal silently recreated")
	}
}
func TestMappingProfileAllowsProtectedNotYetCreatedPublicFiles(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	p := mappingSetupProfile{Trust: filepath.Join(dir, "trust"), Draft: filepath.Join(dir, "draft"), Proposal: filepath.Join(dir, "proposal"), Approval: filepath.Join(dir, "approval"), CoreBinary: filepath.Join(dir, "core"), CoreSHA256: strings.Repeat("a", 64)}
	for _, f := range []string{p.Trust, p.Draft, p.CoreBinary} {
		if e := os.WriteFile(f, []byte("fixture"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	profile := filepath.Join(dir, "profile")
	raw, _ := json.Marshal(p)
	if e := os.WriteFile(profile, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := readMappingSetup(profile); e != nil {
		t.Fatal("fresh exact output paths rejected", e)
	}
	if e := os.Symlink(p.Trust, p.Proposal); e != nil {
		t.Fatal(e)
	}
	if _, e := readMappingSetup(profile); e == nil {
		t.Fatal("symlink proposal accepted")
	}
}
