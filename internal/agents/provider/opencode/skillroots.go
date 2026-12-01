package opencode

import (
	"path/filepath"

	"github.com/yogasw/wick/internal/agents/skillsync"
)

// opencode's own skill folders (besides the claude-compatible ones it
// also reads): .opencode/skill in a project and ~/.config/opencode/skill
// for the user, plus the plural spelling newer releases accept.
func init() {
	for _, dir := range []string{"skill", "skills"} {
		skillsync.RegisterSkillRoot(skillsync.SkillRoot{
			Provider: "opencode",
			Rel:      filepath.Join(".opencode", dir),
			Global:   filepath.Join(".config", "opencode", dir),
		})
	}
}
