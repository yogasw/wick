package admin

import (
	"testing"

	"github.com/yogasw/wick/internal/agents/skillsync"
)

func TestInstalledSkillsKeepsFoldersOnly(t *testing.T) {
	got := installedSkills([]skillsync.SkillInfo{
		{Name: "acme-report", IsDir: true},
		{Name: "wick-docs", IsDir: true, Builtin: true},
		{Name: "README.md"},
	})
	if len(got) != 2 || got[0].Source != "global" || got[1].Source != "builtin" {
		t.Fatalf("installed = %+v", got)
	}
}
