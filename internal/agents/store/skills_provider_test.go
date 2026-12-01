package store

import (
	"testing"
	"time"
)

// Each provider's way of loading a skill, as its tool events carry it.
func TestDetectSkillsPerProvider(t *testing.T) {
	cases := []struct {
		provider, tool, input, want, via string
	}{
		{"claude", "Skill", `{"skill":"acme-report","args":""}`, "acme-report", SkillViaTool},
		{"claude", "Read", `{"file_path":"/home/dev/.claude/skills/acme-report/SKILL.md"}`, "acme-report", SkillViaRead},
		{"opencode", "skill", `{"name":"acme-report"}`, "acme-report", SkillViaTool},
		{"opencode", "read", `{"filePath":"/work/proj/.opencode/skill/acme-report/SKILL.md"}`, "acme-report", SkillViaRead},
		{"codex", "shell", `{"command":["bash","-lc","sed -n '1,200p' /home/dev/.codex/skills/acme-report/SKILL.md"]}`, "acme-report", SkillViaRead},
		{"codex", "exec_command", `{"cmd":"cat ~/.agents/skills/acme-report/SKILL.md"}`, "acme-report", SkillViaRead},
		{"omp", "read", `{"path":"/home/dev/.agents/skills/acme-report/SKILL.md"}`, "acme-report", SkillViaRead},
		{"wick", "read_file", `{"path":"/home/dev/.wick/skills/acme-report/SKILL.md"}`, "acme-report", SkillViaRead},
		{"mcp", "acme__load_skill", `{"skill_name":"acme-report"}`, "acme-report", SkillViaTool},
	}
	for _, c := range cases {
		hits := DetectSkills(c.tool, c.input)
		if len(hits) != 1 || hits[0].Name != c.want || hits[0].Via != c.via {
			t.Errorf("%s %s: hits = %+v", c.provider, c.tool, hits)
		}
	}
	if hits := DetectSkills("glob", `{"pattern":"**/SKILL.md"}`); len(hits) != 0 {
		t.Fatalf("a search is not a load: %+v", hits)
	}
	if !isSkillTool("skill") || isSkillTool("skillful") || isSkillTool("acme__skill_list") {
		t.Fatal("skill tool name matching too loose or too strict")
	}
}

// A use records the provider type that ran the turn.
func TestFoldRecordsProvider(t *testing.T) {
	ss := newSessionSkills("s1")
	t0 := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	ss.fold(skillTurn{}, SkillHit{Name: "acme-report", Via: SkillViaTool}, "user-a", ProviderType("opencode/work"), t0)
	ss.fold(skillTurn{}, SkillHit{Name: "acme-report", Via: SkillViaRead}, "user-a", ProviderType("codex"), t0.Add(time.Minute))
	tally := ss.Skills["acme-report"]
	if tally.ByProvider["opencode"] != 1 || tally.ByProvider["codex"] != 1 {
		t.Fatalf("by provider = %v", tally.ByProvider)
	}
	if ss.Events[0].Provider != "opencode" || ss.Events[1].Provider != "codex" {
		t.Fatalf("events = %+v", ss.Events)
	}
}
