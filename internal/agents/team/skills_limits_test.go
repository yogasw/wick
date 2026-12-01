package team

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

// A project's own skill always loads: a name in the hidden list that the
// project carries itself (a moved skill) is never denied at spawn.
func TestLimitsOfKeepsProjectSkills(t *testing.T) {
	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, ".claude", "skills", "alpha-notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := entity.AgentPersona{ID: "a1", DisabledSkills: EncodeSkillNames([]string{"alpha-notes", "beta-report"})}
	got := LimitsOf(p, proj).DisabledSkills
	if !slices.Equal(got, []string{"beta-report"}) {
		t.Errorf("disabled = %v, want [beta-report]", got)
	}
	if got := LimitsOf(p, "").DisabledSkills; len(got) != 2 {
		t.Errorf("no project folder: disabled = %v", got)
	}
}
