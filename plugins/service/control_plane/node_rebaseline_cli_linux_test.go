//go:build linux && !android

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// testRebaselineCLI: temp dirs, injectable root check; the "root-owned" rule
// is the loader rule minus uid 0 (regular, not a symlink, mode 0600).
func testRebaselineCLI(t *testing.T) (*rebaselineCLI, *bytes.Buffer) {
	t.Helper()
	d := persistentTestDir(t)
	out := &bytes.Buffer{}
	c := &rebaselineCLI{out: out, isRoot: func() bool { return true }, anchorPath: filepath.Join(d, "etc", "rebaseline-source-anchor.json"),
		home: filepath.Join(d, "home"), state: filepath.Join(d, "home", "state")}
	c.rootOwned = func(p string) bool {
		st, e := os.Lstat(p)
		return e == nil && st.Mode().IsRegular() && st.Mode().Perm() == 0o600
	}
	for _, p := range []string{filepath.Dir(c.anchorPath), c.home, c.state} {
		if e := os.MkdirAll(p, 0o700); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(filepath.Dir(c.anchorPath), "workspace-recovery.pub"), []byte("pub"), 0o600); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(c.home, 0o700); e != nil {
		t.Fatal(e)
	}
	return c, out
}

// The provisioning helpers refuse tmpfs/ramfs (like production), so fall back
// to a private dir next to the package when TMPDIR is a tmpfs.
func persistentTestDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	var fs unix.Statfs_t
	if unix.Statfs(d, &fs) == nil && fs.Type != unix.TMPFS_MAGIC && fs.Type != unix.RAMFS_MAGIC {
		return d
	}
	d, e := os.MkdirTemp(".", ".rebaseline-cli-test-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if d, e = filepath.Abs(d); e == nil {
		d, e = filepath.EvalSymlinks(d)
	}
	if e != nil {
		t.Fatal(e)
	}
	return d
}

func testAnchor(t *testing.T, c *rebaselineCLI, a rebaselineSourceAnchor) []byte {
	t.Helper()
	raw, e := json.Marshal(a)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(c.anchorPath, raw, 0o600); e != nil {
		t.Fatal(e)
	}
	return raw
}

func sampleAnchor(c *rebaselineCLI) rebaselineSourceAnchor {
	schema := strings.Repeat("c", 64)
	return rebaselineSourceAnchor{Format: rebaselineSourceAnchorFormat, Workspace: "lab", SourceNode: "source-a", GraphID: strings.Repeat("a", 64),
		WorkspaceRecoveryPublicPath: filepath.Join(filepath.Dir(c.anchorPath), "workspace-recovery.pub"), WorkspaceRecoveryFingerprint: strings.Repeat("b", 64), TargetSchemaSHA256: &schema}
}

func TestRebaselineAutoEnableDisablePreservesFields(t *testing.T) {
	c, out := testRebaselineCLI(t)
	testAnchor(t, c, sampleAnchor(c))
	if e := c.auto([]string{"enable", "-dry-run"}); e != nil || !strings.Contains(out.String(), `"autoRebaseline":true`) || !strings.Contains(out.String(), "dry-run") {
		t.Fatalf("dry-run: %v %s", e, out)
	}
	if raw, _ := os.ReadFile(c.anchorPath); strings.Contains(string(raw), "autoRebaseline") {
		t.Fatal("dry-run wrote the anchor")
	}
	if e := c.auto([]string{"enable"}); e != nil {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(c.anchorPath)
	var got rebaselineSourceAnchor
	if !decodeCanonicalBaseline(raw, &got) || !got.AutoRebaseline {
		t.Fatalf("enable not canonical or not set: %s", raw)
	}
	want := sampleAnchor(c)
	want.AutoRebaseline = true
	if got.Workspace != want.Workspace || got.GraphID != want.GraphID || got.WorkspaceRecoveryFingerprint != want.WorkspaceRecoveryFingerprint || got.TargetSchemaSHA256 == nil || *got.TargetSchemaSHA256 != *want.TargetSchemaSHA256 {
		t.Fatalf("fields not preserved: %s", raw)
	}
	if st, _ := os.Stat(c.anchorPath); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	out.Reset()
	if e := c.auto([]string{"enable"}); e != nil || !strings.Contains(out.String(), "already true") {
		t.Fatalf("not idempotent: %v %s", e, out)
	}
	if e := c.auto([]string{"disable"}); e != nil {
		t.Fatal(e)
	}
	raw, _ = os.ReadFile(c.anchorPath)
	orig, _ := json.Marshal(sampleAnchor(c))
	if !bytes.Equal(raw, orig) {
		t.Fatalf("disable did not restore the exact original encoding:\n%s\n%s", raw, orig)
	}
}

func TestRebaselineAutoRefusesWithReason(t *testing.T) {
	c, _ := testRebaselineCLI(t)
	expect := func(args []string, code string) {
		t.Helper()
		if e := c.auto(args); e == nil || !strings.HasPrefix(e.Error(), code) {
			t.Fatalf("%v: want %s, got %v", args, code, e)
		}
	}
	expect([]string{"maybe"}, "usage")
	expect([]string{"enable", "-force"}, "rebaseline_auto_invalid_options")
	expect([]string{"enable"}, "rebaseline_anchor_missing")
	c.isRoot = func() bool { return false }
	expect([]string{"enable"}, "rebaseline_auto_requires_root")
	c.isRoot = func() bool { return true }
	raw := testAnchor(t, c, sampleAnchor(c))
	os.Chmod(c.anchorPath, 0o644)
	expect([]string{"enable"}, "rebaseline_anchor_not_root_owned")
	os.Chmod(c.anchorPath, 0o600)
	os.WriteFile(c.anchorPath, append([]byte(" "), raw...), 0o600)
	expect([]string{"enable"}, "rebaseline_anchor_invalid")
	os.WriteFile(c.anchorPath, bytes.Replace(raw, []byte(`"workspace"`), []byte(`"extra":1,"workspace"`), 1), 0o600)
	expect([]string{"enable"}, "rebaseline_anchor_invalid")
	bad := sampleAnchor(c)
	bad.Format = "other"
	testAnchor(t, c, bad)
	expect([]string{"enable"}, "rebaseline_anchor_format")
	bad = sampleAnchor(c)
	bad.WorkspaceRecoveryFingerprint = "nope"
	testAnchor(t, c, bad)
	expect([]string{"enable"}, "rebaseline_anchor_invalid_fields")
	if c.run("rebaseline-auto", []string{"enable"}) != 1 {
		t.Fatal("refusal did not exit 1")
	}
}
