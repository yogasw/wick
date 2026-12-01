package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/agents/skillsync"
	"github.com/yogasw/wick/internal/agents/team"
	"github.com/yogasw/wick/internal/agents/usagereport"
	teamagents "github.com/yogasw/wick/internal/connectors/team-agents"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/tool"
)

// agent_skills.go is the per-agent curation of the GLOBAL skill library:
// which global skills an agent loads (mode all | selected, with a hidden
// list), how often it used each, and "Move to this agent" — a copy of a
// global skill into the agent's own project, hiding the global one for it.
//
// The hidden list is the agent's DisabledSkills: the same list the spawn
// already denies (claude) and names in the prompt (every provider). Mode
// is not stored on its own: "selected" is a hidden list with at least one
// global skill in it, "all" is none. Built-in entries in the list (set in
// the Skills tab) are kept as they are; this API never hides a built-in.

// Skill modes of skills_set.
const (
	SkillModeAll      = "all"
	SkillModeSelected = "selected"
)

// SkillUsageSource answers one agent's skill uses, keyed by skill name.
// projectID is the agent's project. Wired by the server to the usage
// ledger (usage_skills); nil = no usage shown.
type SkillUsageSource func(ctx context.Context, projectID string) (map[string]usagereport.SkillRow, error)

var skillUsage struct {
	mu sync.RWMutex
	fn SkillUsageSource
}

// SetSkillUsageSource wires the usage behind the agent skill views.
func SetSkillUsageSource(fn SkillUsageSource) {
	skillUsage.mu.Lock()
	skillUsage.fn = fn
	skillUsage.mu.Unlock()
}

func agentSkillUses(ctx context.Context, projectID string) map[string]usagereport.SkillRow {
	skillUsage.mu.RLock()
	fn := skillUsage.fn
	skillUsage.mu.RUnlock()
	if fn == nil || projectID == "" {
		return nil
	}
	rows, err := fn(ctx, projectID)
	if err != nil {
		return nil
	}
	return rows
}

// globalSkillNames is the set of installed global (not built-in) skills.
func globalSkillNames(skills []skillsync.SkillInfo) map[string]bool {
	out := map[string]bool{}
	for _, s := range skills {
		if !s.Builtin {
			out[s.Name] = true
		}
	}
	return out
}

// skillMode is the mode the hidden list disabled stands for.
func skillMode(disabled []string, global map[string]bool) string {
	if slices.ContainsFunc(disabled, func(n string) bool { return global[n] }) {
		return SkillModeSelected
	}
	return SkillModeAll
}

// nextHiddenSkills is the agent's new DisabledSkills for skills_set:
// every entry that is not a global skill stays (built-in switches, a
// skill no longer installed), the global ones are replaced by hidden
// (mode selected) or cleared (mode all). ignored are the names of hidden
// that are not global skills: built-in ones cannot be hidden here.
func nextHiddenSkills(current []string, mode string, hidden []string, global map[string]bool) (next, ignored []string, err error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = SkillModeSelected
	}
	if mode != SkillModeAll && mode != SkillModeSelected {
		return nil, nil, errors.New("mode is all or selected")
	}
	next = slices.DeleteFunc(slices.Clone(current), func(n string) bool { return global[n] })
	if mode == SkillModeAll {
		return team.DecodeSkillNames(team.EncodeSkillNames(next)), nil, nil
	}
	for _, n := range hidden {
		n = strings.TrimSpace(n)
		switch {
		case n == "":
		case global[n]:
			next = append(next, n)
		default:
			ignored = append(ignored, n)
		}
	}
	return team.DecodeSkillNames(team.EncodeSkillNames(next)), ignored, nil
}

// agentSkillItem is one row of an agent's skill view.
type agentSkillItem struct {
	skillsync.EffectiveSkill
	// Disabled: switched off for this agent (hidden, for a global one).
	Disabled bool `json:"disabled"`
	// Hideable: a global skill this API may hide (never a built-in).
	Hideable  bool   `json:"hideable"`
	Uses      int    `json:"uses"`
	LastUsed  string `json:"last_used,omitempty"`
	NeverUsed bool   `json:"never_used"`
}

// agentProjectDir is p's project folder, "" when it has none.
func agentProjectDir(p entity.AgentPersona) string {
	if p.ProjectID == "" || globalLayout.BaseDir == "" {
		return ""
	}
	dir, err := project.ResolvePath(globalLayout, p.ProjectID)
	if err != nil {
		return ""
	}
	return dir
}

// buildAgentSkills is p's skill view from the installed skills, its
// project folder and its usage rows.
func buildAgentSkills(p entity.AgentPersona, installed []skillsync.SkillInfo, projectDir string, uses map[string]usagereport.SkillRow) map[string]any {
	localDir := ""
	if projectDir != "" {
		localDir = skillsync.LocalSkillsDir(projectDir)
	}
	off := team.DecodeSkillNames(p.DisabledSkills)
	global := globalSkillNames(installed)
	items := []agentSkillItem{}
	for _, s := range skillsync.EffectiveSkills(localDir, installed) {
		it := agentSkillItem{
			EffectiveSkill: s,
			Disabled:       !s.Required && slices.Contains(off, s.Name),
			Hideable:       s.Source == skillsync.SourceGlobal,
		}
		// Uses are per name: the ledger cannot tell a moved copy from
		// the global one, so both rows show the same count.
		if r, ok := uses[s.Name]; ok && r.Uses > 0 {
			it.Uses, it.LastUsed = r.Uses, r.LastUsed
		} else {
			it.NeverUsed = true
		}
		items = append(items, it)
	}
	hidden := slices.DeleteFunc(slices.Clone(off), func(n string) bool { return !global[n] })
	return map[string]any{
		"agent":     "@" + p.Handle,
		"mode":      skillMode(off, global),
		"hidden":    hidden,
		"items":     items,
		"local_dir": localDir,
	}
}

// agentSkillsView is p's skill view as the API answers it.
func agentSkillsView(ctx context.Context, p entity.AgentPersona) map[string]any {
	return buildAgentSkills(p, skillsync.ListSkills(), agentProjectDir(p), agentSkillUses(ctx, p.ProjectID))
}

// setAgentSkills stores skills_set's mode and hidden list on p.
func setAgentSkills(ctx context.Context, p entity.AgentPersona, mode string, hidden []string) (map[string]any, error) {
	next, ignored, err := nextHiddenSkills(team.DecodeSkillNames(p.DisabledSkills), mode, hidden, globalSkillNames(skillsync.ListSkills()))
	if err != nil {
		return nil, err
	}
	if enc := team.EncodeSkillNames(next); enc != p.DisabledSkills {
		p.DisabledSkills = enc
		if err := globalTeam.Update(ctx, &p); err != nil {
			return nil, err
		}
		globalTeam.Invalidate(p.ID)
	}
	out := agentSkillsView(ctx, p)
	out["status"] = "applied"
	out["note"] = "applies from the agent's next chat start"
	if len(ignored) > 0 {
		out["ignored"] = ignored
		out["ignored_note"] = "not global skills (built-in skills cannot be hidden here, or the name is not installed)"
	}
	return out, nil
}

// moveSkillToAgent copies the global skill name into p's project and
// hides the global one for p. The global copy is never deleted.
func moveSkillToAgent(ctx context.Context, p entity.AgentPersona, name string) (map[string]any, error) {
	name = strings.TrimSpace(name)
	if skillsync.IsBuiltinName(name) {
		return nil, fmt.Errorf("%s is a built-in wick skill: it cannot be moved", name)
	}
	src, ok := skillsync.GlobalSkillPath(name)
	if !ok {
		return nil, fmt.Errorf("no global skill folder named %q", name)
	}
	dir := agentProjectDir(p)
	if dir == "" {
		return nil, fmt.Errorf("@%s has no project folder", p.Handle)
	}
	dest, err := moveSkill(&p, src, dir, name)
	if err != nil {
		return nil, err
	}
	if err := globalTeam.Update(ctx, &p); err != nil {
		return nil, err
	}
	globalTeam.Invalidate(p.ID)
	out := agentSkillsView(ctx, p)
	out["status"] = "applied"
	out["moved"] = name
	out["path"] = dest
	out["note"] = "copied into the agent's project and hidden as a global skill for it; the global copy stays for the other agents"
	return out, nil
}

// moveSkill copies src into projectDir as name and adds name to p's
// hidden list. A skill the project already carries only gets hidden.
func moveSkill(p *entity.AgentPersona, src, projectDir, name string) (string, error) {
	dest, err := skillsync.CopySkillToProject(src, projectDir, name)
	if errors.Is(err, skillsync.ErrSkillInProject) {
		dest, err = filepath.Join(skillsync.LocalSkillsDir(projectDir), name), nil
	}
	if err != nil {
		return "", err
	}
	off := team.DecodeSkillNames(p.DisabledSkills)
	p.DisabledSkills = team.EncodeSkillNames(append(off, name))
	return dest, nil
}

// SkillsGet implements agents.skills_get: another agent's skills, or the
// calling agent's own when agent is empty.
func (o CaptainOps) SkillsGet(ctx context.Context, sessionID, agent string) (any, error) {
	if strings.TrimSpace(agent) == "" {
		if globalTeam == nil {
			return nil, errors.New("agents app is not enabled")
		}
		own := globalTeam.AgentFor(ctx, sessionID)
		if own == nil {
			return nil, errors.New("agent is required: this chat is not a Team agent's")
		}
		return agentSkillsView(ctx, *own), nil
	}
	mgr, err := o.manager(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	p, err := o.target(ctx, mgr, agent)
	if err != nil {
		return nil, err
	}
	return agentSkillsView(ctx, p), nil
}

// skillsWriteTarget is the agent a skills write applies to: another agent
// of the Team that lets the Captain edit its persona, on the owner's own
// request in this chat (a teammate or a schedule never changes it).
func (o CaptainOps) skillsWriteTarget(ctx context.Context, sessionID, agent string) (entity.AgentPersona, error) {
	mgr, err := o.manager(ctx, sessionID)
	if err != nil {
		return entity.AgentPersona{}, err
	}
	if !requestedByOwner(sessionID, mgr.OwnerUserID) {
		return entity.AgentPersona{}, errors.New("only the owner of the Team, asking in their own chat, can change an agent's skills")
	}
	p, err := o.target(ctx, mgr, agent)
	if err != nil {
		return entity.AgentPersona{}, err
	}
	if !team.DecodeCaptainCan(p.CaptainCan).Persona {
		return entity.AgentPersona{}, fmt.Errorf("@%s does not let the Captain edit its settings (its Settings › Captain); ask the owner", p.Handle)
	}
	return p, nil
}

// SkillsSet implements agents.skills_set.
func (o CaptainOps) SkillsSet(ctx context.Context, sessionID string, in teamagents.SkillsSetInput) (any, error) {
	p, err := o.skillsWriteTarget(ctx, sessionID, in.Agent)
	if err != nil {
		return nil, err
	}
	return setAgentSkills(ctx, p, in.Mode, in.Hidden)
}

// SkillsMoveToProject implements agents.skills_move_to_project.
func (o CaptainOps) SkillsMoveToProject(ctx context.Context, sessionID, agent, skill string) (any, error) {
	p, err := o.skillsWriteTarget(ctx, sessionID, agent)
	if err != nil {
		return nil, err
	}
	return moveSkillToAgent(ctx, p, skill)
}

// apiTeamAgentSkillMove handles POST /api/team/agents/{id}/skills/move
// {name}: the owner's "Move to this agent".
func apiTeamAgentSkillMove(c *tool.Ctx) {
	if !teamReady(c) {
		return
	}
	p, ok := loadOwnTeamAgent(c)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<16)).Decode(&req); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	out, err := moveSkillToAgent(c.Context(), p, req.Name)
	if err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, out)
}
