package skillsync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListProjectSkillsAcrossProviderFolders(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{
		".claude/skills/acme-report", ".claude/skills/client-a-notes",
		".codex/skills/acme-report", ".codex/skills/.hidden",
	} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, ".claude/skills/README.md"), []byte("x"), 0o644)
	got := ListProjectSkills(dir)
	want := []ProjectSkill{{"acme-report", "claude"}, {"acme-report", "codex"}, {"client-a-notes", "claude"}}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	if ListProjectSkills("") != nil {
		t.Fatal("no project dir, no skills")
	}
}
