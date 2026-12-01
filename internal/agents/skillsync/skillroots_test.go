package skillsync

import (
	"os"
	"path/filepath"
	"testing"
)

// A provider that registers its skill folder is covered by the project
// listing without any change here; the default folders stay.
func TestRegisteredSkillRootListed(t *testing.T) {
	RegisterSkillRoot(SkillRoot{Provider: "acmecli", Rel: filepath.Join(".acmecli", "skills"), Global: filepath.Join(".config", "acmecli", "skills")})
	dir := t.TempDir()
	for _, rel := range []string{".acmecli/skills/acme-report", ".claude/skills/deck-pdf"} {
		if err := os.MkdirAll(filepath.Join(dir, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]string{}
	for _, s := range ListProjectSkills(dir) {
		got[s.Name] = s.Provider
	}
	if got["acme-report"] != "acmecli" || got["deck-pdf"] != "claude" {
		t.Fatalf("project skills = %v", got)
	}
	home, _ := os.UserHomeDir()
	if l := DirLabel(filepath.Join(home, ".config", "acmecli", "skills")); l != "acmecli" {
		t.Fatalf("registered global label = %q", l)
	}
	RegisterSkillRoot(SkillRoot{Provider: "acmecli", Rel: filepath.Join(".acmecli", "skills"), Global: filepath.Join(".config", "acmecli", "skills")})
	n := 0
	for _, r := range SkillRoots() {
		if r.Provider == "acmecli" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("duplicate registration kept: %d", n)
	}
}
