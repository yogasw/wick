package agents

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/agents/skillsync"
	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/agents/usagereport"
	teamagents "github.com/yogasw/wick/internal/connectors/team-agents"
	"github.com/yogasw/wick/internal/entity"
)

func TestNextHiddenSkills(t *testing.T) {
	global := map[string]bool{"alpha-notes": true, "beta-report": true}

	// Default: nothing hidden, mode all — today's behaviour.
	if got := skillMode(nil, global); got != SkillModeAll {
		t.Errorf("default mode = %s", got)
	}
	next, ignored, err := nextHiddenSkills([]string{"wick-plugins"}, "selected", []string{"alpha-notes", "wick-connectors", "nope"}, global)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(next, []string{"alpha-notes", "wick-plugins"}) {
		t.Errorf("next = %v: the built-in switch stays, the global one is added", next)
	}
	if !slices.Equal(ignored, []string{"wick-connectors", "nope"}) {
		t.Errorf("ignored = %v: built-ins cannot be hidden here", ignored)
	}
	if skillMode(next, global) != SkillModeSelected {
		t.Error("a hidden global skill is mode selected")
	}
	next, _, _ = nextHiddenSkills(next, "all", []string{"beta-report"}, global)
	if !slices.Equal(next, []string{"wick-plugins"}) {
		t.Errorf("mode all = %v: clears only the global skills", next)
	}
	if _, _, err := nextHiddenSkills(nil, "some", nil, global); err == nil {
		t.Error("unknown mode accepted")
	}
}

func TestBuildAgentSkillsIsPerAgent(t *testing.T) {
	installed := []skillsync.SkillInfo{
		{Name: "alpha-notes", IsDir: true},
		{Name: "beta-report", IsDir: true},
		{Name: "wick-connectors", IsDir: true, Builtin: true},
	}
	uses := map[string]usagereport.SkillRow{"beta-report": {Key: "beta-report", Uses: 3, LastUsed: "2026-11-30T10:00:00Z"}}
	a := entity.AgentPersona{Handle: "alpha", DisabledSkills: team.EncodeSkillNames([]string{"alpha-notes"})}
	b := entity.AgentPersona{Handle: "beta", DisabledSkills: "[]"}

	item := func(v map[string]any, name string) agentSkillItem {
		for _, it := range v["items"].([]agentSkillItem) {
			if it.Name == name {
				return it
			}
		}
		t.Fatalf("no %s in %v", name, v["items"])
		return agentSkillItem{}
	}
	va, vb := buildAgentSkills(a, installed, "", uses), buildAgentSkills(b, installed, "", uses)
	if va["mode"] != SkillModeSelected || vb["mode"] != SkillModeAll {
		t.Errorf("modes = %v, %v", va["mode"], vb["mode"])
	}
	if !item(va, "alpha-notes").Disabled || item(vb, "alpha-notes").Disabled {
		t.Error("a hidden skill is off for its agent only")
	}
	if it := item(va, "beta-report"); it.Uses != 3 || it.NeverUsed || it.LastUsed == "" {
		t.Errorf("used skill = %+v", it)
	}
	if !item(va, "alpha-notes").NeverUsed {
		t.Error("a skill with no use is never_used")
	}
	if item(va, "wick-connectors").Hideable || !item(va, "alpha-notes").Hideable {
		t.Error("only global skills are hideable")
	}
}

// withGlobalSkills points the skill dirs at a temp home holding the
// given global skills.
func withGlobalSkills(t *testing.T, names ...string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WICK_DATA_DIR", filepath.Join(home, "data"))
	for _, n := range names {
		dir := filepath.Join(home, ".claude", "skills", n)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+n+"\ndescription: test skill\n---\nbody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestCaptainSkillsSetGetAndMove(t *testing.T) {
	w := withCaptainWorld(t)
	home := withGlobalSkills(t, "alpha-notes", "beta-report")
	ctx := context.Background()
	ops := CaptainOps{}

	out, err := ops.SkillsSet(ctx, "s-captain", teamagents.SkillsSetInput{Agent: "@worker", Mode: "selected", Hidden: []string{"alpha-notes", "wick-connectors"}})
	if err != nil {
		t.Fatal(err)
	}
	if ig, _ := out.(map[string]any)["ignored"].([]string); !slices.Equal(ig, []string{"wick-connectors"}) {
		t.Errorf("ignored = %v: a built-in cannot be hidden", ig)
	}
	worker, _ := globalTeam.Get(ctx, w.worker.ID)
	if got := team.DecodeSkillNames(worker.DisabledSkills); !slices.Equal(got, []string{"alpha-notes"}) {
		t.Errorf("worker hidden = %v", got)
	}
	captain, _ := globalTeam.Get(ctx, w.captain.ID)
	if got := team.DecodeSkillNames(captain.DisabledSkills); len(got) != 0 {
		t.Errorf("other agents keep every skill, captain hidden = %v", got)
	}

	// The agent reads its own; the Captain reads the worker's.
	own, err := ops.SkillsGet(ctx, "s-worker", "")
	if err != nil || own.(map[string]any)["mode"] != SkillModeSelected {
		t.Errorf("own skills = %v, %v", own, err)
	}
	if _, err := ops.SkillsGet(ctx, "s-captain", w.stranger.ID); err == nil {
		t.Error("another owner's agent is readable")
	}

	// Move: copied into the worker's project, global kept and hidden.
	if _, err := ops.SkillsMoveToProject(ctx, "s-captain", "@worker", "beta-report"); err != nil {
		t.Fatal(err)
	}
	worker, _ = globalTeam.Get(ctx, w.worker.ID)
	dir := agentProjectDir(worker)
	if _, err := os.Stat(filepath.Join(skillsync.LocalSkillsDir(dir), "beta-report", "SKILL.md")); err != nil {
		t.Errorf("project copy missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "beta-report", "SKILL.md")); err != nil {
		t.Error("the global copy must never be deleted")
	}
	if got := team.DecodeSkillNames(worker.DisabledSkills); !slices.Contains(got, "beta-report") {
		t.Errorf("moved skill not hidden as a global: %v", got)
	}
	if lim := team.LimitsOf(worker, dir); slices.Contains(lim.DisabledSkills, "beta-report") {
		t.Error("the project copy of a moved skill must still load")
	}
	if _, err := ops.SkillsMoveToProject(ctx, "s-captain", "@worker", "wick-connectors"); err == nil {
		t.Error("a built-in skill was moved")
	}

	// Writes need the owner asking in their own chat.
	line := `{"role":"user","source":"slack","sender":{"id":"U9","channel":"slack","wick_user_id":"u9"}}` + "\n"
	if err := os.WriteFile(globalLayout.SessionConversation("s-captain"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.SkillsSet(ctx, "s-captain", teamagents.SkillsSetInput{Agent: "@worker", Mode: "all"}); err == nil || !strings.Contains(err.Error(), "only the owner") {
		t.Errorf("teammate's word changed skills: %v", err)
	}
}

func TestCaptainSkillsSetHonoursCaptainCan(t *testing.T) {
	w := withCaptainWorld(t)
	withGlobalSkills(t, "alpha-notes")
	ctx := context.Background()
	p, _ := globalTeam.Get(ctx, w.worker.ID)
	p.CaptainCan = team.EncodeCaptainCan(team.CaptainCan{Persona: false})
	if err := globalTeam.Update(ctx, &p); err != nil {
		t.Fatal(err)
	}
	if _, err := (CaptainOps{}).SkillsSet(ctx, "s-captain", teamagents.SkillsSetInput{Agent: "@worker", Mode: "selected", Hidden: []string{"alpha-notes"}}); err == nil ||
		!strings.Contains(err.Error(), "Settings › Captain") {
		t.Errorf("captain_can.persona off must refuse, got %v", err)
	}
}
