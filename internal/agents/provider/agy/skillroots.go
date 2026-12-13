package agy

import (
	"path/filepath"

	"github.com/yogasw/wick/internal/agents/skillsync"
)

// agy's own skill folders: <workspace>/.agents/skills (shared "agents"
// root, already known) and the user-level ~/.gemini/config/skills plus
// ~/.gemini/antigravity-cli/skills the CLI also reads.
func init() {
	skillsync.RegisterSkillRoot(skillsync.SkillRoot{
		Provider: "agy",
		Rel:      filepath.Join(".agents", "skills"),
		Global:   filepath.Join(".gemini", "config", "skills"),
	})
	skillsync.RegisterSkillRoot(skillsync.SkillRoot{
		Provider: "agy",
		Global:   filepath.Join(".gemini", "antigravity-cli", "skills"),
	})
}
