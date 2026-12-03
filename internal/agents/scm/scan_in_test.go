package scm

import (
	"os"
	"path/filepath"
	"testing"
)

// The *In helpers must give the same answers as their walking twins: the
// snapshot path switched to them to stop re-walking the tree per repo.
func TestRepoDirInAndSelectionInMatchWalkingVersions(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"alpha", "beta", "beta/inner", "plain"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"alpha", "beta", "beta/inner"} {
		if err := os.MkdirAll(filepath.Join(root, d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repos, err := DiscoverRepos(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 3 {
		t.Fatalf("want 3 repos, got %v", repos)
	}
	for _, r := range repos {
		want, werr := ResolveRepoDir(root, r.Rel)
		got, gerr := RepoDirIn(root, repos, r.Rel)
		if werr != nil || gerr != nil || want != got {
			t.Fatalf("%s: walk=%q,%v in=%q,%v", r.Rel, want, werr, got, gerr)
		}
	}
	if _, err := RepoDirIn(root, repos, "plain"); err != ErrRepoNotFound {
		t.Fatalf("non-repo dir: want ErrRepoNotFound, got %v", err)
	}
	if _, err := RepoDirIn(root, repos, "../escape"); err != ErrRepoNotFound {
		t.Fatalf("escape: want ErrRepoNotFound, got %v", err)
	}
	for _, stored := range []string{"", "beta/inner", "gone"} {
		want, _ := ResolveSelection(root, stored)
		got, _ := SelectionIn(root, repos, stored)
		if want != got {
			t.Fatalf("stored %q: walk=%+v in=%+v", stored, want, got)
		}
	}
}
