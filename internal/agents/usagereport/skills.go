package usagereport

import (
	"sort"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/store"
)

// skills.go answers "which skills are actually used, by which agents, for
// whom" from each session's skills.json — the skill counterpart of the
// token ledger, under the same window and scope rules. An agent here is
// the project a session runs in (a Team agent is one project), which is
// also where a skill used by one agent only would move to.

// Skill report groupings.
const (
	SkillsBySkill  = "skill"
	SkillsByAgent  = "agent"
	SkillsByPerson = "person"
	// SkillsByProvider rows are provider types (claude, codex, omp…).
	SkillsByProvider = "provider"
	// SkillNoProvider keys uses recorded before the ledger kept the provider.
	SkillNoProvider = "(unknown)"
)

// NoAgent files sessions outside any project.
const NoAgent = "(no project)"

// rowListMax caps the name lists on a row: they say who, the counts say
// how many.
const rowListMax = 10

// InstalledSkill is one skill on disk, for the never-used rows. The
// caller lists them (skillsync) so this package stays off the disk
// layout of provider homes.
type InstalledSkill struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

// SkillsOptions shapes a skills report.
type SkillsOptions struct {
	GroupBy string
	// Agent narrows to one agent: project id or name, case-insensitive.
	// AgentExact matches the project id only — the self scope of a
	// non-admin caller, which must never widen to a look-alike name.
	Agent      string
	AgentExact bool
	// Installed is what the never-used rows are drawn from: the global
	// and built-in skills, plus the agent's own project skills
	// ("project:claude", "project:codex") when the report is for one agent.
	Installed []InstalledSkill
}

// SourceSplit is one source's skills, used and not, so an agent can say
// "these global skills I never use" apart from its own project's.
type SourceSplit struct {
	Used      []string `json:"used"`
	NeverUsed []string `json:"never_used"`
}

// SkillsReport is the usage_skills answer.
type SkillsReport struct {
	Window      string `json:"window"`
	WindowLabel string `json:"window_label"`
	Since       string `json:"since,omitempty"`
	Until       string `json:"until,omitempty"`
	GroupBy     string `json:"group_by"`
	Agent       string `json:"agent,omitempty"`

	Uses     int `json:"uses"`
	Sessions int `json:"sessions"`
	Skills   int `json:"skills"`

	Rows []SkillRow `json:"rows"`
	// NeverUsed lists installed skills with no use in the window. In the
	// skill grouping they are also the trailing rows.
	NeverUsed []InstalledSkill `json:"never_used"`
	// BySource splits used and never-used skill names by source (global,
	// builtin, project:<provider>, plugin).
	BySource map[string]*SourceSplit `json:"by_source"`

	Partial bool   `json:"partial,omitempty"`
	Note    string `json:"note,omitempty"`
}

// SkillRow is one skill, agent or person.
type SkillRow struct {
	Key    string `json:"key"`
	Label  string `json:"label,omitempty"`
	Source string `json:"source,omitempty"`

	Uses      int    `json:"uses"`
	Sessions  int    `json:"sessions"`
	Agents    int    `json:"agents"`
	People    int    `json:"people"` // unattributed uses not counted
	FirstUsed string `json:"first_used,omitempty"`
	LastUsed  string `json:"last_used,omitempty"`

	AgentList  []string `json:"agent_list,omitempty"`
	PeopleList []string `json:"people_list,omitempty"`
	// Providers are the provider types (claude, codex, omp, opencode,
	// wick…) that loaded the skill.
	Providers []string `json:"providers,omitempty"`
	// SkillList is the skills an agent or person row used.
	SkillList []string `json:"skill_list,omitempty"`

	// SingleAgent: a skill only one agent used — a candidate to move out
	// of the global roots into that agent's project.
	SingleAgent bool `json:"single_agent,omitempty"`
	NeverUsed   bool `json:"never_used,omitempty"`
}

const skillsPartialNote = "Some sessions used skills more often than their per-use trail keeps, " +
	"so figures for this range are a floor, not a total. All time is exact."

// skillAcc collects one row.
type skillAcc struct {
	source   string
	uses     int
	sessions map[string]bool
	agents   map[string]bool
	people   map[string]bool
	skills   map[string]bool
	// providers are the provider types behind the uses.
	providers map[string]bool
	first     time.Time
	last      time.Time
}

func (a *skillAcc) add(n int, sessionID, agent, person, skill, provider string, first, last time.Time) {
	if provider != "" && provider != SkillNoProvider {
		a.providers[provider] = true
	}
	a.uses += n
	a.sessions[sessionID] = true
	a.agents[agent] = true
	a.people[person] = true
	a.skills[skill] = true
	if a.first.IsZero() || (!first.IsZero() && first.Before(a.first)) {
		a.first = first
	}
	if last.After(a.last) {
		a.last = last
	}
}

// Skills builds the skills report. Sessions are read from disk on every
// call: the files are small and the report is asked for rarely.
func (b *Builder) Skills(w Window, sc Scope, opt SkillsOptions) (SkillsReport, error) {
	ids, err := session.ListAll(b.Layout)
	if err != nil {
		return SkillsReport{}, err
	}
	return b.skillsFor(ids, w, sc, opt), nil
}

func (b *Builder) skillsFor(ids []string, w Window, sc Scope, opt SkillsOptions) SkillsReport {
	switch opt.GroupBy {
	case SkillsByAgent, SkillsByPerson, SkillsByProvider:
	default:
		opt.GroupBy = SkillsBySkill
	}
	out := SkillsReport{
		Window: w.Key, WindowLabel: w.Label, GroupBy: opt.GroupBy,
		Agent: strings.TrimSpace(opt.Agent), Rows: []SkillRow{}, NeverUsed: []InstalledSkill{},
		BySource: map[string]*SourceSplit{},
	}
	// Where a skill lives, from the inventory: it names a project skill's
	// provider folder, which the recorder cannot see. A project copy wins
	// over a global one of the same name, as it does at load time.
	invSource := map[string]string{}
	for _, s := range opt.Installed {
		if cur, ok := invSource[s.Name]; !ok || (!strings.HasPrefix(cur, store.SkillSourceProject) && strings.HasPrefix(s.Source, store.SkillSourceProject)) {
			invSource[s.Name] = s.Source
		}
	}
	if !w.Since.IsZero() {
		out.Since = w.Since.UTC().Format(time.RFC3339)
	}
	if !w.Until.IsZero() {
		out.Until = w.Until.UTC().Format(time.RFC3339)
	}
	tags := b.Tags
	if tags == nil {
		tags = b.loadTags
	}
	allTime := w.Since.IsZero() && w.Until.IsZero()
	names := map[string]string{} // project id -> name, read once

	rows := map[string]*skillAcc{}
	used := map[string]bool{}
	srcOf := map[string]string{} // used skill -> source
	sessions := map[string]bool{}
	row := func(key string) *skillAcc {
		a := rows[key]
		if a == nil {
			a = &skillAcc{sessions: map[string]bool{}, agents: map[string]bool{}, people: map[string]bool{}, skills: map[string]bool{}, providers: map[string]bool{}}
			rows[key] = a
		}
		return a
	}
	add := func(id, agent, skill, source, person, provider string, n int, first, last time.Time) *skillAcc {
		if person == "" {
			person = NoPerson
		}
		if provider == "" {
			provider = SkillNoProvider
		}
		key := skill
		switch opt.GroupBy {
		case SkillsByAgent:
			key = agent
		case SkillsByPerson:
			key = person
		case SkillsByProvider:
			key = provider
		}
		if inv, ok := invSource[skill]; ok {
			source = inv
		}
		if source == "" {
			source = store.SkillSourceProject
		}
		srcOf[skill] = source
		a := row(key)
		if opt.GroupBy == SkillsBySkill && a.source == "" {
			a.source = source
		}
		a.add(n, id, agent, person, skill, provider, first, last)
		out.Uses += n
		used[skill] = true
		sessions[id] = true
		return a
	}

	for _, id := range ids {
		t := tags(id)
		t.ID = id
		if !sc.Keep(t) {
			continue
		}
		agent := t.ProjectID
		if agent == "" {
			agent = NoAgent
		}
		if opt.AgentExact && t.ProjectID != out.Agent {
			continue
		}
		if out.Agent != "" && !opt.AgentExact && !b.agentMatches(out.Agent, t, names) {
			continue
		}
		ss, err := store.LoadSessionSkills(b.Layout, id)
		if err != nil || len(ss.Skills) == 0 {
			continue
		}
		if allTime {
			for name, tally := range ss.Skills {
				if tally.Count == 0 {
					continue
				}
				attributed := 0
				if opt.GroupBy == SkillsByProvider {
					// The all-time tally splits by provider or by person,
					// not both: a provider row has no people.
					for p, n := range tally.ByProvider {
						add(id, agent, name, tally.Source, "", p, n, tally.FirstAt, tally.LastAt)
						attributed += n
					}
					if rest := tally.Count - attributed; rest > 0 {
						add(id, agent, name, tally.Source, "", "", rest, tally.FirstAt, tally.LastAt)
					}
					continue
				}
				var accs []*skillAcc
				for person, n := range tally.BySender {
					accs = append(accs, add(id, agent, name, tally.Source, person, "", n, tally.FirstAt, tally.LastAt))
					attributed += n
				}
				if rest := tally.Count - attributed; rest > 0 {
					accs = append(accs, add(id, agent, name, tally.Source, "", "", rest, tally.FirstAt, tally.LastAt))
				}
				for _, a := range accs {
					for p := range tally.ByProvider {
						a.providers[p] = true
					}
				}
			}
			continue
		}
		if ss.Dropped > 0 && len(ss.Events) > 0 && ss.Events[0].At.After(w.Since) {
			out.Partial = true
		}
		for _, ev := range ss.Events {
			if !w.Since.IsZero() && ev.At.Before(w.Since) {
				continue
			}
			if !w.Until.IsZero() && !ev.At.Before(w.Until) {
				continue
			}
			src := ""
			if tally := ss.Skills[ev.Skill]; tally != nil {
				src = tally.Source
			}
			add(id, agent, ev.Skill, src, ev.Sender, ev.Provider, 1, ev.At, ev.At)
		}
	}
	if out.Partial {
		out.Note = skillsPartialNote
	}
	out.Sessions = len(sessions)
	out.Skills = len(used)

	for key, a := range rows {
		r := SkillRow{
			Key: key, Source: a.source, Uses: a.uses,
			Sessions: len(a.sessions), Agents: len(a.agents), People: countPeople(a.people),
			AgentList: b.agentLabels(a.agents, names), PeopleList: b.personLabels(a.people),
			Providers: sortedKeys(a.providers),
		}
		if !a.first.IsZero() {
			r.FirstUsed = a.first.UTC().Format(time.RFC3339)
		}
		if !a.last.IsZero() {
			r.LastUsed = a.last.UTC().Format(time.RFC3339)
		}
		switch opt.GroupBy {
		case SkillsBySkill:
			r.SingleAgent = len(a.agents) == 1
		case SkillsByAgent:
			r.Label = b.agentLabel(key, names)
			r.SkillList = sortedKeys(a.skills)
		case SkillsByPerson:
			r.Label = b.personLabel(key)
			r.SkillList = sortedKeys(a.skills)
		}
		out.Rows = append(out.Rows, r)
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		if out.Rows[i].Uses != out.Rows[j].Uses {
			return out.Rows[i].Uses > out.Rows[j].Uses
		}
		return out.Rows[i].Key < out.Rows[j].Key
	})

	installed := append([]InstalledSkill(nil), opt.Installed...)
	sort.Slice(installed, func(i, j int) bool { return installed[i].Name < installed[j].Name })
	for _, s := range installed {
		if s.Name == "" || used[s.Name] {
			continue
		}
		out.NeverUsed = append(out.NeverUsed, s)
		if opt.GroupBy == SkillsBySkill {
			out.Rows = append(out.Rows, SkillRow{Key: s.Name, Source: s.Source, NeverUsed: true})
		}
		split(out.BySource, s.Source).NeverUsed = append(split(out.BySource, s.Source).NeverUsed, s.Name)
	}
	for _, name := range sortedKeys(used) {
		sp := split(out.BySource, srcOf[name])
		sp.Used = append(sp.Used, name)
	}
	return out
}

func split(m map[string]*SourceSplit, source string) *SourceSplit {
	sp := m[source]
	if sp == nil {
		sp = &SourceSplit{Used: []string{}, NeverUsed: []string{}}
		m[source] = sp
	}
	return sp
}

// agentMatches reports whether a session belongs to the asked-for agent:
// its project id or name, or the session's own agent name.
func (b *Builder) agentMatches(want string, t store.SessionTags, names map[string]string) bool {
	if strings.EqualFold(want, t.ProjectID) || (t.Agent != "" && strings.EqualFold(want, t.Agent)) {
		return true
	}
	if t.ProjectID == "" {
		return strings.EqualFold(want, NoAgent)
	}
	return strings.EqualFold(want, b.agentLabel(t.ProjectID, names))
}

func (b *Builder) agentLabel(id string, names map[string]string) string {
	if id == NoAgent {
		return NoAgent
	}
	n, ok := names[id]
	if !ok {
		n = b.projectName(id)
		names[id] = n
	}
	if n == "" {
		return id
	}
	return n
}

func (b *Builder) personLabel(id string) string {
	if n := b.userName(id); n != "" {
		return n
	}
	return id
}

func (b *Builder) agentLabels(set map[string]bool, names map[string]string) []string {
	out := make([]string, 0, len(set))
	for _, k := range sortedKeys(set) {
		out = append(out, b.agentLabel(k, names))
	}
	return capList(out)
}

func (b *Builder) personLabels(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for _, k := range sortedKeys(set) {
		out = append(out, b.personLabel(k))
	}
	return capList(out)
}

// countPeople counts the people behind a row; unattributed uses (a
// schedule, a machine caller) are nobody.
func countPeople(set map[string]bool) int {
	n := len(set)
	if set[NoPerson] {
		n--
	}
	return n
}

func capList(l []string) []string {
	if len(l) > rowListMax {
		return l[:rowListMax]
	}
	return l
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
