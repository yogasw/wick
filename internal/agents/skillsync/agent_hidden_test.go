package skillsync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHiddenSkillsNoteNamesOnlyGlobalSkills(t *testing.T) {
	if got := HiddenSkillsNote(nil); got != "" {
		t.Fatalf("no skip = %q, want empty", got)
	}
	if got := HiddenSkillsNote([]string{"wick-plugins"}); got != "" {
		t.Errorf("a built-in skip is the catalog's job, not the note's: %q", got)
	}
	got := HiddenSkillsNote([]string{"zeta-report", "alpha-notes", "wick-plugins", "alpha-notes"})
	if !strings.Contains(got, "alpha-notes, zeta-report.") || strings.Contains(got, "wick-plugins") {
		t.Errorf("note = %q", got)
	}
	if !strings.Contains(AppendBuiltinCatalog("preset", "alpha-notes"), "## Skills switched off for this agent") {
		t.Error("the prompt of every provider must carry the hidden-skill note")
	}
	if strings.Contains(AppendBuiltinCatalog("preset"), "switched off") {
		t.Error("an agent with nothing hidden must get no note (default unchanged)")
	}
}

func TestCopySkillToProjectCopiesAndKeepsSource(t *testing.T) {
	src := filepath.Join(t.TempDir(), "alpha-notes")
	if err := os.MkdirAll(filepath.Join(src, "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: alpha-notes\n---\nbody"), 0o644)
	os.WriteFile(filepath.Join(src, "refs", "a.md"), []byte("ref"), 0o644)
	proj := t.TempDir()

	dest, err := CopySkillToProject(src, proj, "alpha-notes")
	if err != nil {
		t.Fatal(err)
	}
	if dest != filepath.Join(LocalSkillsDir(proj), "alpha-notes") {
		t.Errorf("dest = %s", dest)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "refs", "a.md")); string(b) != "ref" {
		t.Error("nested file not copied")
	}
	if _, err := os.Stat(filepath.Join(src, "SKILL.md")); err != nil {
		t.Error("the global copy must stay")
	}
	if _, err := CopySkillToProject(src, proj, "alpha-notes"); !errors.Is(err, ErrSkillInProject) {
		t.Errorf("second copy = %v, want ErrSkillInProject", err)
	}
	if got := ListProjectSkills(proj); len(got) != 1 || got[0].Name != "alpha-notes" {
		t.Errorf("project skills = %+v (no temp folder may be left)", got)
	}
	for _, bad := range []string{"", "../x", ".hidden"} {
		if _, err := CopySkillToProject(src, proj, bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
}
