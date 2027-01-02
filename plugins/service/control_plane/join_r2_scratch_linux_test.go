//go:build linux && !android

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeScratchMount struct {
	calls  int
	noswap bool
	target string
	err    error
	same   bool
	path   string
}

func stubScratchMount(t *testing.T, f *fakeScratchMount) {
	t.Helper()
	old := r2ScratchMount
	r2ScratchMount = func(target string, noswap bool) error {
		f.calls++
		f.target, f.noswap = target, noswap
		a, e1 := os.Stat(target)
		b, e2 := os.Stat(f.path)
		f.same = e1 == nil && e2 == nil && os.SameFile(a, b)
		return f.err
	}
	t.Cleanup(func() { r2ScratchMount = old })
}

// scratchHome: a canonical private home plus the default state/credential
// paths the controller would use there.
func scratchHome(t *testing.T) (home, state, credential string) {
	t.Helper()
	home, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(home, 0700); e != nil {
		t.Fatal(e)
	}
	return home, filepath.Join(home, ".local", "state", "wick-control-plane", "device"), filepath.Join(home, ".config", "wick-control-plane", "device-key")
}

func wantScratchCode(t *testing.T, e error, code string) {
	t.Helper()
	if e == nil || !strings.HasPrefix(e.Error(), code+":") {
		t.Fatalf("want %s, got %v", code, e)
	}
}

func TestDefaultR2ScratchCreatedPrivateAndMounted(t *testing.T) {
	home, state, credential := scratchHome(t)
	want := defaultR2ScratchPath(home)
	f := &fakeScratchMount{path: want}
	stubScratchMount(t, f)
	swap, e := r2SwapActive()
	if e != nil {
		t.Skip("no /proc/swaps:", e)
	}
	got, e := resolveR2ScratchRoot("", home, state, credential)
	if e != nil || got != want {
		t.Fatalf("default scratch = %q, %v; want %q", got, e, want)
	}
	if got != filepath.Join(home, ".local", "state", "wick-control-plane", "join-scratch") {
		t.Fatalf("default scratch is not under the node state area: %s", got)
	}
	fi, e := os.Lstat(got)
	if e != nil || !fi.IsDir() || fi.Mode().Perm() != 0700 {
		t.Fatalf("default scratch not created 0700: %v %v", fi, e)
	}
	if parent, e := os.Lstat(filepath.Dir(got)); e != nil || parent.Mode().Perm()&0077 != 0 {
		t.Fatalf("default scratch parent not private: %v %v", parent, e)
	}
	if f.calls != 1 || !f.same || !strings.HasPrefix(f.target, "/proc/self/fd/") || f.noswap != swap {
		t.Fatalf("mount call = %+v, want one call on the verified dir fd with noswap=%t", f, swap)
	}
	// Same rules for the read-only status view: present, not a tmpfs yet.
	if view, e := inspectR2Scratch(got, state, credential); e != nil || !strings.Contains(view, "tmpfs not mounted yet") {
		t.Fatalf("status view = %q, %v", view, e)
	}
}

func TestDefaultR2ScratchRefusals(t *testing.T) {
	t.Run("mount failure", func(t *testing.T) {
		home, state, credential := scratchHome(t)
		f := &fakeScratchMount{path: defaultR2ScratchPath(home), err: os.ErrPermission}
		stubScratchMount(t, f)
		_, e := resolveR2ScratchRoot("", home, state, credential)
		wantScratchCode(t, e, "join_r2_scratch_mount_failed")
	})
	t.Run("non-empty dir is never mounted over", func(t *testing.T) {
		home, state, credential := scratchHome(t)
		path := defaultR2ScratchPath(home)
		if e := os.MkdirAll(path, 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(path, "keep"), []byte("x"), 0600); e != nil {
			t.Fatal(e)
		}
		f := &fakeScratchMount{path: path}
		stubScratchMount(t, f)
		_, e := resolveR2ScratchRoot("", home, state, credential)
		wantScratchCode(t, e, "join_r2_scratch_not_empty")
		if f.calls != 0 {
			t.Fatal("mounted over a non-empty dir")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		home, state, credential := scratchHome(t)
		path := defaultR2ScratchPath(home)
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.Symlink(t.TempDir(), path); e != nil {
			t.Fatal(e)
		}
		f := &fakeScratchMount{path: path}
		stubScratchMount(t, f)
		_, e := resolveR2ScratchRoot("", home, state, credential)
		wantScratchCode(t, e, "join_r2_scratch_symlink")
		if f.calls != 0 {
			t.Fatal("mounted through a symlink")
		}
	})
	t.Run("group readable existing dir", func(t *testing.T) {
		home, state, credential := scratchHome(t)
		path := defaultR2ScratchPath(home)
		if e := os.MkdirAll(path, 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.Chmod(path, 0750); e != nil {
			t.Fatal(e)
		}
		stubScratchMount(t, &fakeScratchMount{path: path})
		_, e := resolveR2ScratchRoot("", home, state, credential)
		wantScratchCode(t, e, "join_r2_scratch_not_private")
	})
	t.Run("default overlaps a configured state dir", func(t *testing.T) {
		home, _, credential := scratchHome(t)
		state := filepath.Join(home, ".local", "state", "wick-control-plane")
		stubScratchMount(t, &fakeScratchMount{path: defaultR2ScratchPath(home)})
		_, e := resolveR2ScratchRoot("", home, state, credential)
		wantScratchCode(t, e, "join_r2_scratch_overlaps_state")
	})
	t.Run("home invalid", func(t *testing.T) {
		_, e := resolveR2ScratchRoot("", "relative/home", "", "")
		wantScratchCode(t, e, "join_r2_scratch_home_invalid")
	})
}

func TestExplicitR2ScratchOverridesAndIsChecked(t *testing.T) {
	home, state, credential := scratchHome(t)
	f := &fakeScratchMount{}
	stubScratchMount(t, f)
	private := filepath.Join(home, "private-scratch")
	if e := os.Mkdir(private, 0700); e != nil {
		t.Fatal(e)
	}
	got, e := resolveR2ScratchRoot(private, home, state, credential)
	if e != nil || got != private {
		t.Fatalf("explicit scratch = %q, %v; want %q", got, e, private)
	}
	if _, e := os.Lstat(defaultR2ScratchPath(home)); !os.IsNotExist(e) {
		t.Fatal("explicit override still created the default scratch")
	}
	open := filepath.Join(home, "open-scratch")
	if e := os.Mkdir(open, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(open, 0777); e != nil {
		t.Fatal(e)
	}
	link := filepath.Join(home, "link-scratch")
	if e := os.Symlink(private, link); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(home, "file-scratch")
	if e := os.WriteFile(file, nil, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(state, 0700); e != nil {
		t.Fatal(e)
	}
	inState := filepath.Join(state, "scratch")
	if e := os.Mkdir(inState, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(filepath.Dir(credential), 0700); e != nil {
		t.Fatal(e)
	}
	inCredential := filepath.Join(filepath.Dir(credential), "scratch")
	if e := os.Mkdir(inCredential, 0700); e != nil {
		t.Fatal(e)
	}
	throughLink := filepath.Join(link, "sub")
	if e := os.Mkdir(filepath.Join(private, "sub"), 0700); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct{ path, code string }{
		{"relative/scratch", "join_r2_scratch_not_canonical"},
		{home + "/./x/..", "join_r2_scratch_not_canonical"},
		{filepath.Join(home, "missing"), "join_r2_scratch_missing"},
		{link, "join_r2_scratch_symlink"},
		{throughLink, "join_r2_scratch_not_canonical"},
		{file, "join_r2_scratch_not_directory"},
		{open, "join_r2_scratch_not_private"},
		{inState, "join_r2_scratch_overlaps_state"},
		{home, "join_r2_scratch_overlaps_state"}, // state inside the scratch
		{inCredential, "join_r2_scratch_overlaps_credential"},
	} {
		_, e := resolveR2ScratchRoot(tc.path, home, state, credential)
		wantScratchCode(t, e, tc.code)
	}
	if f.calls != 0 {
		t.Fatal("the plugin must never mount over an explicit scratch path")
	}
	if _, e := inspectR2Scratch(open, state, credential); e == nil {
		t.Fatal("status view accepted an unsafe scratch")
	}
}

func TestMirrorRuntimeDefaultFollowsFollowerConfig(t *testing.T) {
	cfg := ""
	c := newPairingController(func(k string) string {
		if k == cfgMirrorRuntime {
			return cfg
		}
		return ""
	}, nil)
	if got, want := c.mirrorRuntimeEnabled(), rootOwnedRebaselinePath(mirrorFollowerConfigPath); got != want {
		t.Fatalf("empty physical_mirror_runtime = %t, want follower-config presence %t", got, want)
	}
	cfg = "false"
	if c.mirrorRuntimeEnabled() {
		t.Fatal("explicit false must keep the mirror off")
	}
	cfg = "true"
	if !c.mirrorRuntimeEnabled() {
		t.Fatal("explicit true must keep working")
	}
}
